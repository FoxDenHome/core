// FUSE frontend: mounts a denfs mirror on Linux.
#define FUSE_USE_VERSION 31
#include <fuse.h>

#include <errno.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#include "denfs.h"
#include "fusefront.h"

static denfs *FS;
static uid_t owner_uid;
static gid_t owner_gid;

#define COMMIT_AGE 5

// FUSE runs single-threaded (-s); the lock is only against the commit thread.
static pthread_mutex_t L = PTHREAD_MUTEX_INITIALIZER;
static pthread_t committer;
static volatile bool stopping;

static void *commit_loop(void *arg) {
    while (!stopping) {
        sleep(1);
        pthread_mutex_lock(&L);
        if (FS) denfs_maybe_commit(FS, COMMIT_AGE);
        pthread_mutex_unlock(&L);
    }
    return NULL;
}

static int done(int r) {
    denfs_maybe_commit(FS, COMMIT_AGE);
    return r;
}

static int split_parent(const char *path, uint64_t *dir, const char **name) {
    const char *slash = strrchr(path, '/');
    if (!slash || !slash[1]) return -EINVAL;
    *name = slash + 1;
    char buf[4096];
    size_t n = (size_t)(slash - path);
    if (n >= sizeof(buf)) return -ENAMETOOLONG;
    memcpy(buf, path, n);
    buf[n] = 0;
    return denfs_resolve(FS, n ? buf : "/", dir);
}

static void fill_stat(const denfs_stat *s, struct stat *st) {
    memset(st, 0, sizeof(*st));
    st->st_ino = s->ino;
    st->st_mode = s->mode;
    st->st_nlink = s->nlink;
    st->st_uid = owner_uid;
    st->st_gid = owner_gid;
    st->st_size = (off_t)s->size;
    st->st_blocks = (blkcnt_t)s->blocks;
    st->st_blksize = 65536;
    st->st_atim.tv_sec = s->atime;
    st->st_atim.tv_nsec = s->atime_ns;
    st->st_mtim.tv_sec = s->mtime;
    st->st_mtim.tv_nsec = s->mtime_ns;
    st->st_ctim.tv_sec = s->ctime;
    st->st_ctim.tv_nsec = s->ctime_ns;
}

static int f_getattr(const char *path, struct stat *st, struct fuse_file_info *fi) {
    uint64_t ino;
    int r = fi ? (ino = fi->fh, 0) : denfs_resolve(FS, path, &ino);
    if (r) return r;
    denfs_stat s;
    if ((r = denfs_getattr(FS, ino, &s))) return r;
    fill_stat(&s, st);
    return 0;
}

typedef struct rd_ctx {
    void *buf;
    fuse_fill_dir_t filler;
} rd_ctx;

static int rd_cb(void *ctx, const char *name, uint64_t ino, uint32_t mode, uint64_t next) {
    rd_ctx *c = ctx;
    struct stat st = {.st_ino = ino, .st_mode = mode};
    return c->filler(c->buf, name, &st, 0, 0);
}

static int f_readdir(const char *path, void *buf, fuse_fill_dir_t filler, off_t off, struct fuse_file_info *fi,
                     enum fuse_readdir_flags flags) {
    uint64_t ino;
    int r = denfs_resolve(FS, path, &ino);
    if (r) return r;
    filler(buf, ".", NULL, 0, 0);
    filler(buf, "..", NULL, 0, 0);
    rd_ctx c = {buf, filler};
    return denfs_readdir(FS, ino, 0, rd_cb, &c);
}

static int f_mkdir(const char *path, mode_t mode) {
    uint64_t dir;
    const char *name;
    int r = split_parent(path, &dir, &name);
    return done(r ? r : denfs_mkdir(FS, dir, name, mode, NULL));
}

static int f_unlink(const char *path) {
    uint64_t dir;
    const char *name;
    int r = split_parent(path, &dir, &name);
    return done(r ? r : denfs_unlink(FS, dir, name));
}

static int f_rmdir(const char *path) {
    uint64_t dir;
    const char *name;
    int r = split_parent(path, &dir, &name);
    return done(r ? r : denfs_rmdir(FS, dir, name));
}

static int f_symlink(const char *target, const char *path) {
    uint64_t dir;
    const char *name;
    int r = split_parent(path, &dir, &name);
    return done(r ? r : denfs_symlink(FS, dir, name, target, NULL));
}

static int f_readlink(const char *path, char *buf, size_t size) {
    uint64_t ino;
    int r = denfs_resolve(FS, path, &ino);
    return r ? r : denfs_readlink(FS, ino, buf, size);
}

static int f_rename(const char *from, const char *to, unsigned int flags) {
    if (flags & ~RENAME_NOREPLACE) return -EINVAL;
    uint64_t od, nd;
    const char *on, *nn;
    int r = split_parent(from, &od, &on);
    if (!r) r = split_parent(to, &nd, &nn);
    if (r) return r;
    return done(denfs_rename(FS, od, on, nd, nn, (flags & RENAME_NOREPLACE) ? DENFS_RENAME_NOREPLACE : 0));
}

static int setattr(const char *path, struct fuse_file_info *fi, int mask, const denfs_stat *s) {
    uint64_t ino;
    int r = fi ? (ino = fi->fh, 0) : denfs_resolve(FS, path, &ino);
    return done(r ? r : denfs_setattr(FS, ino, mask, s));
}

static int f_chmod(const char *path, mode_t mode, struct fuse_file_info *fi) {
    denfs_stat s = {.mode = mode};
    return setattr(path, fi, DENFS_SET_MODE, &s);
}

static int f_chown(const char *path, uid_t uid, gid_t gid, struct fuse_file_info *fi) {
    return 0; // ownership isn't meaningful on the device; everything belongs to the mounter
}

static int f_truncate(const char *path, off_t size, struct fuse_file_info *fi) {
    denfs_stat s = {.size = (uint64_t)size};
    return setattr(path, fi, DENFS_SET_SIZE, &s);
}

static int f_utimens(const char *path, const struct timespec tv[2], struct fuse_file_info *fi) {
    denfs_stat s = {0};
    int mask = 0;
    struct timespec now;
    clock_gettime(CLOCK_REALTIME, &now);
    for (int i = 0; i < 2; i++) {
        if (tv[i].tv_nsec == UTIME_OMIT) continue;
        struct timespec t = tv[i].tv_nsec == UTIME_NOW ? now : tv[i];
        if (i == 0) {
            s.atime = t.tv_sec;
            s.atime_ns = (uint32_t)t.tv_nsec;
            mask |= DENFS_SET_ATIME;
        } else {
            s.mtime = t.tv_sec;
            s.mtime_ns = (uint32_t)t.tv_nsec;
            mask |= DENFS_SET_MTIME;
        }
    }
    return setattr(path, fi, mask, &s);
}

static int f_create(const char *path, mode_t mode, struct fuse_file_info *fi) {
    uint64_t dir, ino;
    const char *name;
    int r = split_parent(path, &dir, &name);
    if (!r) r = denfs_create(FS, dir, name, mode, &ino);
    if (!r) r = denfs_open(FS, ino);
    if (!r) fi->fh = ino;
    return done(r);
}

static int f_open(const char *path, struct fuse_file_info *fi) {
    uint64_t ino;
    int r = denfs_resolve(FS, path, &ino);
    if (!r && (fi->flags & O_TRUNC)) {
        denfs_stat s = {.size = 0};
        r = denfs_setattr(FS, ino, DENFS_SET_SIZE, &s);
    }
    if (!r) r = denfs_open(FS, ino);
    if (!r) fi->fh = ino;
    return done(r);
}

static int f_read(const char *path, char *buf, size_t size, off_t off, struct fuse_file_info *fi) {
    return (int)denfs_read(FS, fi->fh, (uint64_t)off, buf, size);
}

static int f_write(const char *path, const char *buf, size_t size, off_t off, struct fuse_file_info *fi) {
    uint64_t o = (uint64_t)off;
    if (fi->flags & O_APPEND) {
        denfs_stat s;
        int r = denfs_getattr(FS, fi->fh, &s);
        if (r) return r;
        o = s.size;
    }
    return done((int)denfs_write(FS, fi->fh, o, buf, size));
}

static int f_release(const char *path, struct fuse_file_info *fi) { return done(denfs_release(FS, fi->fh)); }

static int f_fsync(const char *path, int datasync, struct fuse_file_info *fi) { return denfs_fsync(FS, fi->fh); }

static int f_statfs(const char *path, struct statvfs *st) {
    denfs_fsinfo i;
    denfs_statfs(FS, &i);
    memset(st, 0, sizeof(*st));
    st->f_bsize = st->f_frsize = i.block_size;
    st->f_blocks = i.total_blocks;
    st->f_bfree = i.free_blocks;
    st->f_bavail = i.avail_blocks;
    st->f_namemax = DENFS_NAME_MAX;
    return 0;
}

static void *f_init(struct fuse_conn_info *conn, struct fuse_config *cfg) {
    cfg->use_ino = 1;
    cfg->hard_remove = 1; // denfs keeps unlinked-but-open files itself
    cfg->nullpath_ok = 0;
    pthread_create(&committer, NULL, commit_loop, NULL);
    return NULL;
}

static void f_destroy(void *data) {
    stopping = true;
    pthread_join(committer, NULL);
    int r = denfs_unmount(FS);
    if (r) fprintf(stderr, "denfs: final commit failed: %s\n", strerror(-r));
    FS = NULL;
}

#define WRAP(name, params, args)                                                                                       \
    static int w_##name params {                                                                                       \
        pthread_mutex_lock(&L);                                                                                        \
        int r = f_##name args;                                                                                         \
        pthread_mutex_unlock(&L);                                                                                      \
        return r;                                                                                                      \
    }
WRAP(getattr, (const char *p, struct stat *st, struct fuse_file_info *fi), (p, st, fi))
WRAP(readlink, (const char *p, char *b, size_t n), (p, b, n))
WRAP(mkdir, (const char *p, mode_t m), (p, m))
WRAP(unlink, (const char *p), (p))
WRAP(rmdir, (const char *p), (p))
WRAP(symlink, (const char *t, const char *p), (t, p))
WRAP(rename, (const char *a, const char *b, unsigned int f), (a, b, f))
WRAP(chmod, (const char *p, mode_t m, struct fuse_file_info *fi), (p, m, fi))
WRAP(chown, (const char *p, uid_t u, gid_t g, struct fuse_file_info *fi), (p, u, g, fi))
WRAP(truncate, (const char *p, off_t s, struct fuse_file_info *fi), (p, s, fi))
WRAP(open, (const char *p, struct fuse_file_info *fi), (p, fi))
WRAP(read, (const char *p, char *b, size_t n, off_t o, struct fuse_file_info *fi), (p, b, n, o, fi))
WRAP(write, (const char *p, const char *b, size_t n, off_t o, struct fuse_file_info *fi), (p, b, n, o, fi))
WRAP(statfs, (const char *p, struct statvfs *st), (p, st))
WRAP(release, (const char *p, struct fuse_file_info *fi), (p, fi))
WRAP(fsync, (const char *p, int d, struct fuse_file_info *fi), (p, d, fi))
WRAP(readdir, (const char *p, void *b, fuse_fill_dir_t f, off_t o, struct fuse_file_info *fi, enum fuse_readdir_flags fl), (p, b, f, o, fi, fl))
WRAP(create, (const char *p, mode_t m, struct fuse_file_info *fi), (p, m, fi))
WRAP(utimens, (const char *p, const struct timespec tv[2], struct fuse_file_info *fi), (p, tv, fi))

static const struct fuse_operations ops = {
    .getattr = w_getattr,
    .readlink = w_readlink,
    .mkdir = w_mkdir,
    .unlink = w_unlink,
    .rmdir = w_rmdir,
    .symlink = w_symlink,
    .rename = w_rename,
    .chmod = w_chmod,
    .chown = w_chown,
    .truncate = w_truncate,
    .open = w_open,
    .read = w_read,
    .write = w_write,
    .statfs = w_statfs,
    .release = w_release,
    .fsync = w_fsync,
    .readdir = w_readdir,
    .init = f_init,
    .destroy = f_destroy,
    .create = w_create,
    .utimens = w_utimens,
};

int fuse_front_main(denfs *fs, const char *mountpoint, bool foreground, bool readonly) {
    FS = fs;
    owner_uid = getuid();
    owner_gid = getgid();
    char *args[8];
    int n = 0;
    args[n++] = "denfs";
    args[n++] = "-s"; // denfs is single-threaded
    if (foreground) args[n++] = "-f";
    args[n++] = "-o";
    args[n++] = readonly ? "fsname=denfs,subtype=denfs,ro" : "fsname=denfs,subtype=denfs";
    args[n++] = (char *)mountpoint;
    args[n] = NULL;
    return fuse_main(n, args, &ops, NULL);
}
