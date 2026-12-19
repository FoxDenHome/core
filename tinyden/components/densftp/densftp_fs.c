// wolfSSH file access (myFilesystem.h) on denfs, confined to the session's
// root directory. Every call locks the filesystem for its duration.
#include <errno.h>
#include <stdlib.h>
#include <string.h>

#include <wolfssh/ssh.h>
#include <wolfssh/wolfsftp.h>

#include "densftp_int.h"
#include "myFilesystem.h"

struct dsf_dir {
    uint64_t ino;
    uint64_t cookie;
    int phase; // 0: ".", 1: "..", 2: entries, 3: done
    struct dirent ent;
};

// ---- Locking and path resolution ------------------------------------------------

static uint32_t cur_mount; // valid while locked

static void unlock(void) { dsf_ops.release(dsf_ops.ctx); }

static denfs *lock(void) {
    denfs *fs = dsf_ops.acquire(dsf_ops.ctx, &cur_mount);
    if (!fs) dsf_ops.release(dsf_ops.ctx);
    return fs;
}

// Lock for an operation on handle h: fails if h is from an earlier mount.
static denfs *lock_for(dsf_handle *h) {
    denfs *fs = lock();
    if (fs && h->mount_id != cur_mount) {
        unlock();
        return NULL;
    }
    return fs;
}

static int fail(int r) {
    errno = r < 0 ? -r : EIO;
    return -1;
}

// Finish an operation: unlock, map a denfs result to the 0 / -1 convention.
static int done(int r) {
    unlock();
    return r < 0 ? fail(r) : 0;
}

static int session_root(dsf_session *s, denfs *fs, uint64_t *root) {
    if (!s->home) {
        *root = DENFS_ROOT_INO;
        return 0;
    }
    return denfs_lookup(fs, DENFS_ROOT_INO, s->user, root);
}

// Walk `path` from the session root. ".." never leaves the root.
static int resolve(dsf_session *s, denfs *fs, const char *path, uint64_t *out) {
    uint64_t root, cur;
    int r = session_root(s, fs, &root);
    if (r) return r;
    cur = root;
    char comp[DENFS_NAME_MAX + 1];
    for (const char *p = path; *p;) {
        while (*p == '/') p++;
        if (!*p) break;
        const char *e = strchr(p, '/');
        size_t n = e ? (size_t)(e - p) : strlen(p);
        if (n > DENFS_NAME_MAX) return -ENAMETOOLONG;
        memcpy(comp, p, n);
        comp[n] = 0;
        p += n;
        if (!strcmp(comp, ".")) continue;
        if (!strcmp(comp, "..")) {
            if (cur != root && (r = denfs_lookup(fs, cur, "..", &cur))) return r;
            continue;
        }
        denfs_stat st;
        if ((r = denfs_getattr(fs, cur, &st))) return r;
        if (!S_ISDIR(st.mode)) return -ENOTDIR;
        if ((r = denfs_lookup(fs, cur, comp, &cur))) return r;
    }
    *out = cur;
    return 0;
}

// Resolve everything but the last component; name gets the last component.
static int resolve_parent(dsf_session *s, denfs *fs, const char *path, uint64_t *dir, char *name) {
    size_t len = strlen(path);
    while (len > 1 && path[len - 1] == '/') len--;
    size_t start = len;
    while (start > 0 && path[start - 1] != '/') start--;
    size_t n = len - start;
    if (n == 0) return -EINVAL;
    if (n > DENFS_NAME_MAX) return -ENAMETOOLONG;
    memcpy(name, path + start, n);
    name[n] = 0;
    if (!strcmp(name, ".") || !strcmp(name, "..")) return -EINVAL;
    char *parent = malloc(start + 2);
    if (!parent) return -ENOMEM;
    memcpy(parent, path, start);
    parent[start] = 0;
    int r = resolve(s, fs, parent, dir);
    free(parent);
    return r;
}

static dsf_handle *handle(dsf_session *s, int fd) {
    if (fd < 0 || fd >= DSF_MAX_FDS || !s->fds[fd].used) return NULL;
    return &s->fds[fd];
}

static void to_stat(const denfs_stat *d, struct stat *st) {
    memset(st, 0, sizeof(*st));
    st->st_ino = (ino_t)d->ino;
    st->st_mode = (mode_t)d->mode;
    st->st_nlink = (nlink_t)d->nlink;
    st->st_size = (off_t)d->size;
    st->st_atime = (time_t)d->atime;
    st->st_mtime = (time_t)d->mtime;
    st->st_ctime = (time_t)d->ctime;
}

// ---- Files --------------------------------------------------------------------------

int dsf_open(void *vs, const char *path, int flags, int mode) {
    dsf_session *s = vs;
    int fd = -1;
    for (int i = 0; i < DSF_MAX_FDS; i++)
        if (!s->fds[i].used) {
            fd = i;
            break;
        }
    if (fd < 0) return fail(-EMFILE);
    denfs *fs = lock();
    if (!fs) return fail(-EIO);
    uint64_t ino;
    int r = resolve(s, fs, path, &ino);
    if (r == 0) {
        denfs_stat st;
        if ((flags & O_CREAT) && (flags & O_EXCL))
            r = -EEXIST;
        else if ((r = denfs_getattr(fs, ino, &st)) == 0 && !S_ISREG(st.mode))
            r = S_ISDIR(st.mode) ? -EISDIR : -EINVAL;
        else if (r == 0 && (flags & O_TRUNC))
            r = denfs_setattr(fs, ino, DENFS_SET_SIZE, &(denfs_stat){.size = 0});
    } else if (r == -ENOENT && (flags & O_CREAT)) {
        uint64_t dir;
        char name[DENFS_NAME_MAX + 1];
        r = resolve_parent(s, fs, path, &dir, name);
        if (r == 0) r = denfs_create(fs, dir, name, (uint32_t)(mode & 0777), &ino);
    }
    if (r == 0) r = denfs_open(fs, ino);
    uint32_t mount_id = cur_mount;
    unlock();
    if (r) return fail(r);
    s->fds[fd] = (dsf_handle){
        .used = true, .ino = ino, .mount_id = mount_id, .written = (flags & (O_TRUNC | O_CREAT)) != 0};
    return fd;
}

int dsf_close(void *vs, int fd) {
    dsf_session *s = vs;
    dsf_handle *h = handle(s, fd);
    if (!h) return fail(-EBADF);
    int r = 0;
    denfs *fs = lock_for(h); // a handle from an earlier mount just goes away
    if (fs) {
        r = denfs_release(fs, h->ino);
        if (r == 0 && h->written && dsf_cfg.commit_on_close) r = denfs_sync(fs);
        unlock();
    }
    h->used = false;
    return r ? fail(r) : 0;
}

void dsf_session_close_all(dsf_session *s) {
    for (int i = 0; i < DSF_MAX_FDS; i++)
        if (s->fds[i].used) dsf_close(s, i);
}

static uint64_t offset(const unsigned int *o) { return (uint64_t)o[0] | ((uint64_t)o[1] << 32); }

int dsf_pread(void *vs, int fd, unsigned char *buf, unsigned int sz, const unsigned int *off) {
    dsf_handle *h = handle(vs, fd);
    if (!h) return fail(-EBADF);
    denfs *fs = lock_for(h);
    if (!fs) return fail(-EIO);
    long n = denfs_read(fs, h->ino, offset(off), buf, sz);
    unlock();
    if (n > 0 && dsf_ops.io_hint) dsf_ops.io_hint(dsf_ops.ctx, h->mount_id, h->ino, offset(off) + (uint64_t)n, false);
    return n < 0 ? fail((int)n) : (int)n;
}

int dsf_pwrite(void *vs, int fd, const unsigned char *buf, unsigned int sz, const unsigned int *off) {
    dsf_handle *h = handle(vs, fd);
    if (!h) return fail(-EBADF);
    denfs *fs = lock_for(h);
    if (!fs) return fail(-EIO);
    long n = denfs_write(fs, h->ino, offset(off), buf, sz);
    unlock();
    if (n < 0) {
        dsf_log(DENFS_LOG_WARN, "%s: write of %u bytes at %llu failed: %ld", ((dsf_session *)vs)->user, sz,
                (unsigned long long)offset(off), n);
        return fail((int)n);
    }
    h->written = true;
    if (dsf_ops.io_hint) dsf_ops.io_hint(dsf_ops.ctx, h->mount_id, h->ino, offset(off) + (uint64_t)n, true);
    return (int)n;
}

int dsf_append(void *vs, int fd, const unsigned char *buf, unsigned int sz) {
    dsf_handle *h = handle(vs, fd);
    if (!h) return fail(-EBADF);
    denfs *fs = lock_for(h);
    if (!fs) return fail(-EIO);
    denfs_stat st;
    long n = denfs_getattr(fs, h->ino, &st);
    if (n == 0) n = denfs_write(fs, h->ino, st.size, buf, sz);
    unlock();
    if (n < 0) return fail((int)n);
    h->written = true;
    return (int)n;
}

int dsf_fstat(void *vs, int fd, struct stat *st) {
    dsf_handle *h = handle(vs, fd);
    if (!h) return fail(-EBADF);
    denfs *fs = lock_for(h);
    if (!fs) return fail(-EIO);
    denfs_stat d;
    int r = denfs_getattr(fs, h->ino, &d);
    if (r == 0) to_stat(&d, st);
    return done(r);
}

int dsf_stat(void *vs, const char *path, struct stat *st) {
    denfs *fs = lock();
    if (!fs) return fail(-EIO);
    uint64_t ino;
    denfs_stat d;
    int r = resolve(vs, fs, path, &ino);
    if (r == 0) r = denfs_getattr(fs, ino, &d);
    if (r == 0) to_stat(&d, st);
    return done(r);
}

static int setattr_fd(dsf_session *s, int fd, int mask, const denfs_stat *st) {
    dsf_handle *h = handle(s, fd);
    if (!h) return fail(-EBADF);
    denfs *fs = lock_for(h);
    if (!fs) return fail(-EIO);
    if (mask & DENFS_SET_SIZE) h->written = true;
    return done(denfs_setattr(fs, h->ino, mask, st));
}

static int setattr_path(dsf_session *s, const char *path, int mask, const denfs_stat *st) {
    denfs *fs = lock();
    if (!fs) return fail(-EIO);
    uint64_t ino;
    int r = resolve(s, fs, path, &ino);
    if (r == 0) r = denfs_setattr(fs, ino, mask, st);
    if (r == 0 && (mask & DENFS_SET_SIZE) && dsf_cfg.commit_on_close) r = denfs_sync(fs);
    return done(r);
}

int dsf_ftruncate(void *vs, int fd, uint64_t size) {
    return setattr_fd(vs, fd, DENFS_SET_SIZE, &(denfs_stat){.size = size});
}
int dsf_truncate(void *vs, const char *path, uint64_t size) {
    return setattr_path(vs, path, DENFS_SET_SIZE, &(denfs_stat){.size = size});
}
int dsf_chmod(void *vs, const char *path, int mode) {
    return setattr_path(vs, path, DENFS_SET_MODE, &(denfs_stat){.mode = (uint32_t)mode});
}
int dsf_fchmod(void *vs, int fd, int mode) {
    return setattr_fd(vs, fd, DENFS_SET_MODE, &(denfs_stat){.mode = (uint32_t)mode});
}
int dsf_settime(void *vs, const char *path, uint32_t atime, uint32_t mtime) {
    return setattr_path(vs, path, DENFS_SET_ATIME | DENFS_SET_MTIME, &(denfs_stat){.atime = atime, .mtime = mtime});
}
int dsf_fsettime(void *vs, int fd, uint32_t atime, uint32_t mtime) {
    return setattr_fd(vs, fd, DENFS_SET_ATIME | DENFS_SET_MTIME, &(denfs_stat){.atime = atime, .mtime = mtime});
}

// ---- Namespace ------------------------------------------------------------------------

typedef int (*name_op)(denfs *fs, uint64_t dir, const char *name, void *arg);

static int on_parent(dsf_session *s, const char *path, name_op op, void *arg) {
    denfs *fs = lock();
    if (!fs) return fail(-EIO);
    uint64_t dir;
    char name[DENFS_NAME_MAX + 1];
    int r = resolve_parent(s, fs, path, &dir, name);
    if (r == 0) r = op(fs, dir, name, arg);
    return done(r);
}

static int op_mkdir(denfs *fs, uint64_t dir, const char *name, void *arg) {
    return denfs_mkdir(fs, dir, name, (uint32_t)(*(int *)arg & 0777), NULL);
}
static int op_rmdir(denfs *fs, uint64_t dir, const char *name, void *arg) { return denfs_rmdir(fs, dir, name); }
static int op_unlink(denfs *fs, uint64_t dir, const char *name, void *arg) { return denfs_unlink(fs, dir, name); }

int dsf_mkdir(void *vs, const char *path, int mode) { return on_parent(vs, path, op_mkdir, &mode); }
int dsf_rmdir(void *vs, const char *path) { return on_parent(vs, path, op_rmdir, NULL); }
int dsf_remove(void *vs, const char *path) { return on_parent(vs, path, op_unlink, NULL); }

int dsf_rename(void *vs, const char *from, const char *to) {
    denfs *fs = lock();
    if (!fs) return fail(-EIO);
    uint64_t od, nd;
    char on[DENFS_NAME_MAX + 1], nn[DENFS_NAME_MAX + 1];
    int r = resolve_parent(vs, fs, from, &od, on);
    if (r == 0) r = resolve_parent(vs, fs, to, &nd, nn);
    if (r == 0) r = denfs_rename(fs, od, on, nd, nn, 0);
    return done(r);
}

// ---- Directories ------------------------------------------------------------------------

int dsf_opendir(void *vs, dsf_dir_t *out, const char *path) {
    denfs *fs = lock();
    if (!fs) return fail(-EIO);
    uint64_t ino;
    denfs_stat st;
    int r = resolve(vs, fs, path, &ino);
    if (r == 0) r = denfs_getattr(fs, ino, &st);
    if (r == 0 && !S_ISDIR(st.mode)) r = -ENOTDIR;
    unlock();
    if (r) return fail(r);
    struct dsf_dir *d = calloc(1, sizeof(*d));
    if (!d) return fail(-ENOMEM);
    d->ino = ino;
    *out = d;
    return 0;
}

typedef struct rd_one {
    struct dsf_dir *d;
    bool got;
} rd_one;

static int rd_cb(void *ctx, const char *name, uint64_t ino, uint32_t mode, uint64_t next) {
    rd_one *o = ctx;
    strncpy(o->d->ent.d_name, name, sizeof(o->d->ent.d_name) - 1);
    o->d->ent.d_name[sizeof(o->d->ent.d_name) - 1] = 0;
    o->d->ent.d_ino = (ino_t)ino;
    o->d->cookie = next;
    o->got = true;
    return 1; // one at a time
}

struct dirent *dsf_readdir(void *vs, dsf_dir_t d) {
    if (!d) return NULL;
    if (d->phase < 2) {
        strcpy(d->ent.d_name, d->phase == 0 ? "." : "..");
        d->phase++;
        return &d->ent;
    }
    if (d->phase > 2) return NULL;
    denfs *fs = lock();
    if (!fs) return NULL;
    rd_one o = {d, false};
    int r = denfs_readdir(fs, d->ino, d->cookie, rd_cb, &o);
    unlock();
    if (r || !o.got) {
        d->phase = 3;
        return NULL;
    }
    return &d->ent;
}

int dsf_closedir(void *vs, dsf_dir_t d) {
    free(d);
    return 0;
}

void dsf_rewinddir(void *vs, dsf_dir_t d) {
    if (!d) return;
    d->phase = 0;
    d->cookie = 0;
}

// ---- Session setup -----------------------------------------------------------------------

int dsf_session_setup(dsf_session *s) {
    if (!s->home) return 0;
    denfs *fs = lock();
    if (!fs) return -EIO;
    uint64_t ino;
    int r = denfs_lookup(fs, DENFS_ROOT_INO, s->user, &ino);
    if (r == -ENOENT) {
        r = denfs_mkdir(fs, DENFS_ROOT_INO, s->user, 0700, &ino);
        if (r == 0) r = denfs_sync(fs);
        if (r == 0) dsf_log(DENFS_LOG_INFO, "created home directory for %s", s->user);
    }
    unlock();
    return r;
}

// ---- Attributes (wolfSSH calls these directly with WOLFSSH_USER_FILESYSTEM) ---------------

static void fill_attr(WS_SFTP_FILEATRB *a, const struct stat *st) {
    memset(a, 0, sizeof(*a));
    a->flags = WOLFSSH_FILEATRB_SIZE | WOLFSSH_FILEATRB_UIDGID | WOLFSSH_FILEATRB_PERM | WOLFSSH_FILEATRB_TIME;
    a->sz[0] = (word32)((uint64_t)st->st_size & 0xFFFFFFFF);
    a->sz[1] = (word32)((uint64_t)st->st_size >> 32);
    a->per = (word32)st->st_mode;
    a->atime = (word32)st->st_atime;
    a->mtime = (word32)st->st_mtime;
}

int SFTP_GetAttributes(void *fs, const char *fileName, WS_SFTP_FILEATRB *atr, byte noFollow, void *heap) {
    struct stat st;
    if (dsf_stat(fs, fileName, &st) != 0) return WS_BAD_FILE_E;
    fill_attr(atr, &st);
    return WS_SUCCESS;
}

int SFTP_GetAttributes_Handle(WOLFSSH *ssh, WFD fd, char *name, WS_SFTP_FILEATRB *atr) {
    struct stat st;
    if (dsf_fstat(wolfSSH_GetFilesystemHandle(ssh), fd, &st) != 0) return WS_BAD_FILE_E;
    fill_attr(atr, &st);
    return WS_SUCCESS;
}
