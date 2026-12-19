// Files and directories on top of the tree.
#include "denfs_int.h"

#include <stdio.h>

#define DIRENT_HDR 14 // ino u64, mode u32, namelen u16
#define CHUNK_ITEM_MAX (CHUNK_HDR + INLINE_MAX)

// ---- Encoding --------------------------------------------------------------------

void inode_decode(const uint8_t *p, dinode *in) {
    in->mode = ld32(p);
    in->uid = ld32(p + 4);
    in->gid = ld32(p + 8);
    in->nlink = ld32(p + 12);
    in->flags = ld32(p + 16);
    in->size = ld64(p + 20);
    in->parent = ld64(p + 28);
    in->atime = (int64_t)ld64(p + 36);
    in->mtime = (int64_t)ld64(p + 44);
    in->ctime = (int64_t)ld64(p + 52);
    in->btime = (int64_t)ld64(p + 60);
    in->atime_ns = ld32(p + 68);
    in->mtime_ns = ld32(p + 72);
    in->ctime_ns = ld32(p + 76);
    in->btime_ns = ld32(p + 80);
}

static void inode_encode(uint8_t *p, const dinode *in) {
    st32(p, in->mode);
    st32(p + 4, in->uid);
    st32(p + 8, in->gid);
    st32(p + 12, in->nlink);
    st32(p + 16, in->flags);
    st64(p + 20, in->size);
    st64(p + 28, in->parent);
    st64(p + 36, (uint64_t)in->atime);
    st64(p + 44, (uint64_t)in->mtime);
    st64(p + 52, (uint64_t)in->ctime);
    st64(p + 60, (uint64_t)in->btime);
    st32(p + 68, in->atime_ns);
    st32(p + 72, in->mtime_ns);
    st32(p + 76, in->ctime_ns);
    st32(p + 80, in->btime_ns);
}

void chunk_decode(const uint8_t *p, uint32_t len, dchunk *c) {
    memset(c, 0, sizeof(*c));
    if (len < CHUNK_HDR) return;
    c->gen = ld64(p);
    c->len = ld32(p + 8);
    c->csum = ld64(p + 12);
    c->nfrag = p[20];
    c->flags = p[21];
    if (c->flags & CHUNK_INLINE) {
        c->nfrag = 0;
        c->inline_data = p + CHUNK_HDR;
        return;
    }
    if (c->nfrag > MAX_FRAGS || len < CHUNK_HDR + (uint32_t)c->nfrag * FRAG_SIZE) c->nfrag = 0;
    for (int i = 0; i < c->nfrag; i++) {
        c->frag[i].addr = ld64(p + CHUNK_HDR + i * FRAG_SIZE);
        c->frag[i].nblocks = ld16(p + CHUNK_HDR + i * FRAG_SIZE + 8);
    }
}

static uint32_t chunk_encode(uint8_t *p, const dchunk *c, const uint8_t *inline_data) {
    st64(p, c->gen);
    st32(p + 8, c->len);
    st64(p + 12, c->csum);
    p[20] = (uint8_t)c->nfrag;
    p[21] = c->flags;
    if (c->flags & CHUNK_INLINE) {
        memcpy(p + CHUNK_HDR, inline_data, c->len);
        return CHUNK_HDR + c->len;
    }
    for (int i = 0; i < c->nfrag; i++) {
        st64(p + CHUNK_HDR + i * FRAG_SIZE, c->frag[i].addr);
        st16(p + CHUNK_HDR + i * FRAG_SIZE + 8, (uint16_t)c->frag[i].nblocks);
    }
    return CHUNK_HDR + (uint32_t)c->nfrag * FRAG_SIZE;
}

static uint64_t name_hash(const char *name, size_t len) {
    uint64_t h = denfs_xxh64(name, len, 0x64656e66);
    return ((h & 0x00FFFFFFFFFFFFFFULL) | 1) << 8;
}

static int check_name(const char *name) {
    size_t n = strlen(name);
    if (n == 0) return -EINVAL;
    if (n > DENFS_NAME_MAX) return -ENAMETOOLONG;
    if (strchr(name, '/')) return -EINVAL;
    if (!strcmp(name, ".") || !strcmp(name, "..")) return -EINVAL;
    return 0;
}

static void stamp(denfs *fs, int64_t *s, uint32_t *ns) { *s = now_s(fs, ns); }

// ---- Inodes ----------------------------------------------------------------------

static int inode_get(denfs *fs, uint64_t ino, dinode *in) {
    uint8_t buf[DINODE_SIZE];
    uint32_t len;
    int r = bt_get(fs, &(dkey){ino, T_INODE, 0}, buf, sizeof(buf), &len);
    if (r) return r;
    if (len != DINODE_SIZE) return -EIO;
    inode_decode(buf, in);
    return 0;
}

static int inode_put(denfs *fs, uint64_t ino, const dinode *in) {
    uint8_t buf[DINODE_SIZE];
    inode_encode(buf, in);
    return bt_put(fs, &(dkey){ino, T_INODE, 0}, buf, DINODE_SIZE);
}

int fs_make_root(denfs *fs) {
    dinode in = {.mode = S_IFDIR | 0755, .nlink = 2, .parent = DENFS_ROOT_INO};
    stamp(fs, &in.mtime, &in.mtime_ns);
    in.atime = in.ctime = in.btime = in.mtime;
    in.atime_ns = in.ctime_ns = in.btime_ns = in.mtime_ns;
    uint8_t buf[DINODE_SIZE];
    inode_encode(buf, &in);
    return bt_insert(fs, &(dkey){DENFS_ROOT_INO, T_INODE, 0}, buf, DINODE_SIZE);
}

// ---- Chunks ----------------------------------------------------------------------

static int chunk_item(denfs *fs, uint64_t ino, uint64_t idx, uint8_t *item, dchunk *c) {
    uint32_t len;
    int r = bt_get(fs, &(dkey){ino, T_CHUNK, idx}, item, CHUNK_ITEM_MAX, &len);
    if (r) return r;
    if (len > CHUNK_ITEM_MAX) return -EIO;
    chunk_decode(item, len, c);
    return 0;
}

static rchunk *rc_find(denfs *fs, uint64_t ino, uint64_t idx, const dchunk *c) {
    for (size_t i = 0; i < fs->nrc; i++) {
        rchunk *e = &fs->rc[i];
        if (e->used && e->ino == ino && e->idx == idx && e->gen == c->gen && e->addr == c->frag[0].addr &&
            e->len == c->len)
            return e;
    }
    return NULL;
}

// The read cache entry holding an extent chunk, reading it in if needed.
static int rc_load(denfs *fs, uint64_t ino, uint64_t idx, const dchunk *c, rchunk **out) {
    rchunk *e = rc_find(fs, ino, idx, c);
    if (!e) {
        uint32_t nb = 0;
        for (int i = 0; i < c->nfrag; i++) nb += c->frag[i].nblocks;
        if ((uint64_t)nb * fs->bs < c->len || (uint64_t)nb * fs->bs > DENFS_CHUNK_SIZE) return -EIO;
        for (size_t i = 0; i < fs->nrc; i++)
            if (!e || !fs->rc[i].used || (e->used && fs->rc[i].lru < e->lru)) e = &fs->rc[i];
        e->used = false;
        int r = io_read_verified(fs, c->frag, c->nfrag, c->len, c->csum, e->buf);
        if (r) return r;
        memset(e->buf + c->len, 0, DENFS_CHUNK_SIZE - c->len);
        *e = (rchunk){.used = true, .ino = ino, .idx = idx, .gen = c->gen, .addr = c->frag[0].addr,
                      .len = c->len, .buf = e->buf};
    }
    e->lru = ++fs->wc_tick;
    *out = e;
    return 0;
}

// A chunk's data (DENFS_CHUNK_SIZE bytes, zeroed past its length): in the
// read cache, or in fs->scratch for inline and missing chunks. Valid until
// the next call that reads chunks or uses fs->scratch.
static int chunk_get(denfs *fs, uint64_t ino, uint64_t idx, const uint8_t **data, uint32_t *lenp) {
    uint8_t item[CHUNK_ITEM_MAX];
    dchunk c;
    int r = chunk_item(fs, ino, idx, item, &c);
    if (r == -ENOENT) {
        memset(fs->scratch, 0, DENFS_CHUNK_SIZE);
        *data = fs->scratch;
        *lenp = 0;
        return 0;
    }
    if (r) return r;
    if (c.len > DENFS_CHUNK_SIZE) return -EIO;
    if (c.flags & CHUNK_INLINE) {
        if (denfs_xxh64(c.inline_data, c.len, 0) != c.csum) {
            // Inline data sits in a checksummed metadata block, so this means a bug
            dlog(fs, DENFS_LOG_ERR, "inline data of inode %llu has a bad checksum", (unsigned long long)ino);
            return -EIO;
        }
        memcpy(fs->scratch, c.inline_data, c.len);
        memset(fs->scratch + c.len, 0, DENFS_CHUNK_SIZE - c.len);
        *data = fs->scratch;
    } else {
        rchunk *e;
        if ((r = rc_load(fs, ino, idx, &c, &e))) return r;
        *data = e->buf;
    }
    *lenp = c.len;
    return 0;
}

// Read a chunk into buf (DENFS_CHUNK_SIZE), zero-filled past its length.
static int chunk_read(denfs *fs, uint64_t ino, uint64_t idx, uint8_t *buf, uint32_t *lenp) {
    const uint8_t *data;
    int r = chunk_get(fs, ino, idx, &data, lenp);
    if (r == 0 && data != buf) memcpy(buf, data, DENFS_CHUNK_SIZE);
    return r;
}

static void chunk_free_blocks(denfs *fs, const dchunk *c) {
    for (int i = 0; i < c->nfrag; i++) alloc_free(fs, c->frag[i].addr, c->frag[i].nblocks, c->gen);
}

// Write a chunk (buf is DENFS_CHUNK_SIZE; bytes past len are zeroed here) and
// point the tree at it, freeing the old copy.
static int chunk_store(denfs *fs, uint64_t ino, uint64_t idx, uint8_t *buf, uint32_t len) {
    int r = check_rw(fs);
    if (r) return r;
    if (fs->wb.active && fs->wb.ino == ino && fs->wb.idx == idx) fs->wb.stale = true; // this is newer
    uint8_t olditem[CHUNK_ITEM_MAX], item[CHUNK_ITEM_MAX];
    dchunk old, c = {.gen = fs->txn, .len = len};
    bool had = (r = chunk_item(fs, ino, idx, olditem, &old)) == 0;
    if (r && r != -ENOENT) return r;
    r = 0;
    if (len == 0) {
        if (!had) return 0;
        if ((r = bt_delete(fs, &(dkey){ino, T_CHUNK, idx}))) return r;
        chunk_free_blocks(fs, &old);
        return 0;
    }
    c.csum = denfs_xxh64(buf, len, 0);
    if (len <= INLINE_MAX) {
        c.flags = CHUNK_INLINE;
    } else {
        uint32_t nb = (len + fs->bs - 1) / fs->bs;
        memset(buf + len, 0, (size_t)nb * fs->bs - len);
        if ((r = alloc_data(fs, nb, c.frag, &c.nfrag))) return r;
        const uint8_t *p = buf;
        for (int i = 0; i < c.nfrag && r == 0; i++) {
            r = io_write(fs, c.frag[i].addr, p, c.frag[i].nblocks);
            p += (size_t)c.frag[i].nblocks * fs->bs;
        }
    }
    uint32_t ilen = chunk_encode(item, &c, buf);
    if (r == 0) r = bt_put(fs, &(dkey){ino, T_CHUNK, idx}, item, ilen);
    if (r) {
        chunk_free_blocks(fs, &c);
        return r;
    }
    if (had) chunk_free_blocks(fs, &old);
    return 0;
}

// ---- Write-back chunk cache ------------------------------------------------------

static wchunk *wc_find(denfs *fs, uint64_t ino, uint64_t idx) {
    for (size_t i = 0; i < fs->nwc; i++)
        if (fs->wc[i].used && fs->wc[i].ino == ino && fs->wc[i].idx == idx) return &fs->wc[i];
    return NULL;
}

static int wc_flush(denfs *fs, wchunk *w) {
    if (!w->used || !w->dirty) return 0;
    int r = chunk_store(fs, w->ino, w->idx, w->buf, w->len);
    if (r == 0) w->dirty = false;
    return r;
}

int wc_flush_all(denfs *fs) {
    for (size_t i = 0; i < fs->nwc; i++) {
        int r = wc_flush(fs, &fs->wc[i]);
        if (r) return r;
    }
    return 0;
}

static void wc_drop_ino(denfs *fs, uint64_t ino, uint64_t from_idx) {
    for (size_t i = 0; i < fs->nwc; i++)
        if (fs->wc[i].used && fs->wc[i].ino == ino && fs->wc[i].idx >= from_idx) fs->wc[i].used = false;
}

// The write-back running (denfs_wb_*) writes from this chunk's buffer. Before
// the buffer changes, the chunk gets a copy and the write-back keeps the
// original.
static void wc_unshare(denfs *fs, wchunk *w) {
    if (!w->wb) return;
    memcpy(fs->wb.spare, w->buf, DENFS_CHUNK_SIZE);
    uint8_t *b = w->buf;
    w->buf = fs->wb.spare;
    fs->wb.spare = b; // the write-back's until it ends; nothing else is shared
    w->wb = false;
}

// Get the buffer for (ino, idx) for a write of n bytes at coff.
static int wc_get(denfs *fs, uint64_t ino, uint64_t idx, uint32_t coff, uint32_t n, wchunk **out) {
    wchunk *w = wc_find(fs, ino, idx);
    if (!w) {
        wchunk *busy = NULL;
        for (size_t i = 0; i < fs->nwc; i++) {
            if (!fs->wc[i].used) {
                w = &fs->wc[i];
                break;
            }
            if (fs->wc[i].wb) { // it would be written out a second time, synchronously
                busy = &fs->wc[i];
                continue;
            }
            if (!w || fs->wc[i].lru < w->lru) w = &fs->wc[i];
        }
        if (!w) w = busy;
        int r = wc_flush(fs, w);
        if (r) return r;
        w->used = false;
        wc_unshare(fs, w);
        uint8_t item[CHUNK_ITEM_MAX];
        dchunk c;
        r = chunk_item(fs, ino, idx, item, &c);
        if (r && r != -ENOENT) return r;
        if (r == -ENOENT || (coff == 0 && n >= c.len)) {
            // Nothing there, or the write replaces all of it: skip the read.
            // No need to zero the buffer: what's past len is never read.
            w->len = 0;
        } else if ((r = chunk_read(fs, ino, idx, w->buf, &w->len))) {
            return r;
        }
        w->used = true;
        w->dirty = false;
        w->ino = ino;
        w->idx = idx;
    }
    wc_unshare(fs, w); // the caller writes to it
    w->lru = ++fs->wc_tick;
    *out = w;
    return 0;
}

// ---- Directory entries -----------------------------------------------------------

typedef struct dentry {
    uint64_t ino;
    uint32_t mode;
    const char *name;
    uint16_t namelen;
} dentry;

static const uint8_t *dentry_next(const uint8_t *p, const uint8_t *end, dentry *e) {
    if (end - p < DIRENT_HDR) return NULL;
    e->ino = ld64(p);
    e->mode = ld32(p + 8);
    e->namelen = ld16(p + 12);
    if (end - p < DIRENT_HDR + e->namelen) return NULL;
    e->name = (const char *)p + DIRENT_HDR;
    return p + DIRENT_HDR + e->namelen;
}

static int dir_lookup(denfs *fs, uint64_t dir, const char *name, uint64_t *ino, uint32_t *mode) {
    size_t nl = strlen(name);
    dkey k = {dir, T_DIRENT, name_hash(name, nl)};
    dpath p;
    int r = bt_search(fs, &k, &p, 0, false);
    if (r == 0) {
        uint32_t len;
        const uint8_t *d = li_data(p.n[0], p.slot[0], &len), *end = d + len;
        dentry e;
        r = -ENOENT;
        while ((d = dentry_next(d, end, &e))) {
            if (e.namelen == nl && memcmp(e.name, name, nl) == 0) {
                *ino = e.ino;
                if (mode) *mode = e.mode;
                r = 0;
                break;
            }
        }
    } else if (r == 1) {
        r = -ENOENT;
    }
    path_release(fs, &p);
    return r;
}

static int dir_add(denfs *fs, uint64_t dir, const char *name, uint64_t ino, uint32_t mode) {
    size_t nl = strlen(name);
    dkey k = {dir, T_DIRENT, name_hash(name, nl)};
    uint32_t cap = max_item(fs), len = 0;
    uint8_t *buf = d_malloc(cap);
    if (!buf) return -ENOMEM;
    int r = bt_get(fs, &k, buf, cap, &len);
    if (r == 0) {
        const uint8_t *d = buf, *end = buf + len;
        dentry e;
        while ((d = dentry_next(d, end, &e)))
            if (e.namelen == nl && memcmp(e.name, name, nl) == 0) r = -EEXIST;
    } else if (r == -ENOENT) {
        r = 0;
        len = 0;
    }
    if (r == 0 && len + DIRENT_HDR + nl > cap) r = -ENOSPC; // absurd number of hash collisions
    if (r == 0) {
        uint8_t *e = buf + len;
        st64(e, ino);
        st32(e + 8, mode);
        st16(e + 12, (uint16_t)nl);
        memcpy(e + DIRENT_HDR, name, nl);
        r = bt_put(fs, &k, buf, len + DIRENT_HDR + (uint32_t)nl);
    }
    free(buf);
    return r;
}

static int dir_remove(denfs *fs, uint64_t dir, const char *name) {
    size_t nl = strlen(name);
    dkey k = {dir, T_DIRENT, name_hash(name, nl)};
    uint32_t cap = max_item(fs), len = 0;
    uint8_t *buf = d_malloc(cap);
    if (!buf) return -ENOMEM;
    int r = bt_get(fs, &k, buf, cap, &len);
    if (r == 0) {
        uint8_t *d = buf, *end = buf + len;
        dentry e;
        r = -ENOENT;
        for (uint8_t *next; (next = (uint8_t *)dentry_next(d, end, &e)); d = next) {
            if (e.namelen == nl && memcmp(e.name, name, nl) == 0) {
                memmove(d, next, (size_t)(end - next));
                len -= (uint32_t)(next - d);
                r = len ? bt_put(fs, &k, buf, len) : bt_delete(fs, &k);
                break;
            }
        }
    }
    free(buf);
    return r;
}

static int dir_empty(denfs *fs, uint64_t dir) {
    dpath p;
    int r = bt_seek(fs, &(dkey){dir, T_DIRENT, 0}, &p);
    if (r == 0) {
        dkey k;
        li_key(p.n[0], p.slot[0], &k);
        r = (k.obj == dir && k.type == T_DIRENT) ? -ENOTEMPTY : 0;
    } else if (r == 1) {
        r = 0;
    }
    path_release(fs, &p);
    return r;
}

// ---- Deleting inodes -----------------------------------------------------------------

static bool is_open(denfs *fs, uint64_t ino) {
    for (size_t i = 0; i < fs->nopen; i++)
        if (fs->open[i].ino == ino) return true;
    return false;
}

// Delete items of `ino` with type `type` and offset >= from, freeing chunk blocks.
static int delete_items(denfs *fs, uint64_t ino, uint8_t type, uint64_t from) {
    if (type == T_CHUNK && fs->wb.active && fs->wb.ino == ino && fs->wb.idx >= from) fs->wb.stale = true;
    for (;;) {
        dpath p;
        int r = bt_seek(fs, &(dkey){ino, type, from}, &p);
        if (r == 1) {
            path_release(fs, &p);
            return 0;
        }
        if (r < 0) {
            path_release(fs, &p);
            return r;
        }
        dkey k;
        li_key(p.n[0], p.slot[0], &k);
        dchunk c = {0};
        if (k.obj == ino && k.type == type && type == T_CHUNK) {
            uint32_t len;
            const uint8_t *cd = li_data(p.n[0], p.slot[0], &len);
            chunk_decode(cd, len, &c);
        }
        path_release(fs, &p);
        if (k.obj != ino || k.type != type) return 0;
        if ((r = bt_delete(fs, &k))) return r;
        chunk_free_blocks(fs, &c);
        if (fs->ndirty >= fs->opts.max_dirty_nodes && (r = commit(fs))) return r;
    }
}

// Remove an unlinked inode and its data. An orphan item covers the work, so a
// crash part way through finishes at the next mount.
static int inode_destroy(denfs *fs, uint64_t ino) {
    dkey ok = {0, T_ORPHAN, ino};
    int r = bt_insert(fs, &ok, NULL, 0);
    if (r && r != -EEXIST) return r;
    wc_drop_ino(fs, ino, 0);
    if ((r = delete_items(fs, ino, T_CHUNK, 0))) return r;
    if ((r = delete_items(fs, ino, T_SYMLINK, 0))) return r;
    r = bt_delete(fs, &(dkey){ino, T_INODE, 0});
    if (r && r != -ENOENT) return r;
    return bt_delete(fs, &ok);
}

// Drop the last name of a non-directory: destroy it now, or when the last
// handle closes.
static int inode_unlinked(denfs *fs, uint64_t ino) {
    if (!is_open(fs, ino)) return inode_destroy(fs, ino);
    dinode in;
    int r = inode_get(fs, ino, &in);
    if (r) return r;
    in.nlink = 0;
    stamp(fs, &in.ctime, &in.ctime_ns);
    if ((r = inode_put(fs, ino, &in))) return r;
    r = bt_insert(fs, &(dkey){0, T_ORPHAN, ino}, NULL, 0);
    return r == -EEXIST ? 0 : r;
}

int fs_process_orphans(denfs *fs) {
    for (;;) {
        dpath p;
        int r = bt_seek(fs, &(dkey){0, T_ORPHAN, 0}, &p);
        dkey k = {0};
        if (r == 0) li_key(p.n[0], p.slot[0], &k);
        path_release(fs, &p);
        if (r == 1 || (r == 0 && (k.obj != 0 || k.type != T_ORPHAN))) return 0;
        if (r < 0) return r;
        dlog(fs, DENFS_LOG_INFO, "deleting orphaned inode %llu", (unsigned long long)k.off);
        if ((r = inode_destroy(fs, k.off))) return r;
    }
}

// ---- Namespace API ---------------------------------------------------------------

static void to_stat(uint64_t ino, const dinode *in, denfs_stat *st) {
    memset(st, 0, sizeof(*st));
    st->ino = ino;
    st->mode = in->mode;
    st->uid = in->uid;
    st->gid = in->gid;
    st->nlink = in->nlink;
    st->size = in->size;
    st->blocks = (in->size + 511) / 512;
    st->atime = in->atime;
    st->mtime = in->mtime;
    st->ctime = in->ctime;
    st->btime = in->btime;
    st->atime_ns = in->atime_ns;
    st->mtime_ns = in->mtime_ns;
    st->ctime_ns = in->ctime_ns;
    st->btime_ns = in->btime_ns;
}

int denfs_lookup(denfs *fs, uint64_t dir, const char *name, uint64_t *ino) {
    if (!strcmp(name, ".")) {
        *ino = dir;
        return 0;
    }
    if (!strcmp(name, "..")) {
        dinode in;
        int r = inode_get(fs, dir, &in);
        if (r) return r;
        *ino = in.parent;
        return 0;
    }
    if (strlen(name) > DENFS_NAME_MAX) return -ENAMETOOLONG;
    return dir_lookup(fs, dir, name, ino, NULL);
}

int denfs_resolve(denfs *fs, const char *path, uint64_t *out) {
    uint64_t ino = DENFS_ROOT_INO;
    char comp[DENFS_NAME_MAX + 1];
    const char *p = path;
    while (*p) {
        while (*p == '/') p++;
        if (!*p) break;
        const char *e = strchr(p, '/');
        size_t n = e ? (size_t)(e - p) : strlen(p);
        if (n > DENFS_NAME_MAX) return -ENAMETOOLONG;
        memcpy(comp, p, n);
        comp[n] = 0;
        p += n;
        dinode in;
        int r = inode_get(fs, ino, &in);
        if (r) return r;
        if (!S_ISDIR(in.mode)) return -ENOTDIR;
        if ((r = denfs_lookup(fs, ino, comp, &ino))) return r;
    }
    *out = ino;
    return 0;
}

int denfs_getattr(denfs *fs, uint64_t ino, denfs_stat *st) {
    dinode in;
    int r = inode_get(fs, ino, &in);
    if (r) return r;
    to_stat(ino, &in, st);
    return 0;
}

static int truncate_inode(denfs *fs, uint64_t ino, dinode *in, uint64_t size) {
    int r;
    if (size < in->size) {
        uint64_t keep = (size + DENFS_CHUNK_SIZE - 1) / DENFS_CHUNK_SIZE; // chunks still (partly) in use
        wc_drop_ino(fs, ino, keep);
        if ((r = delete_items(fs, ino, T_CHUNK, keep))) return r;
        uint32_t tail = (uint32_t)(size % DENFS_CHUNK_SIZE);
        if (tail) {
            uint64_t idx = size / DENFS_CHUNK_SIZE;
            wchunk *w;
            // A write of 1 byte at offset 1 never skips the read
            if ((r = wc_get(fs, ino, idx, 1, 1, &w))) return r;
            if (w->len > tail) {
                memset(w->buf + tail, 0, w->len - tail);
                w->len = tail;
                w->dirty = true;
            }
        }
    }
    in->size = size;
    return 0;
}

int denfs_setattr(denfs *fs, uint64_t ino, int mask, const denfs_stat *st) {
    int r = check_rw(fs);
    if (r) return r;
    dinode in;
    if ((r = inode_get(fs, ino, &in))) return r;
    if (mask & DENFS_SET_MODE) in.mode = (in.mode & S_IFMT) | (st->mode & 07777);
    if (mask & DENFS_SET_UID) in.uid = st->uid;
    if (mask & DENFS_SET_GID) in.gid = st->gid;
    if (mask & DENFS_SET_ATIME) {
        in.atime = st->atime;
        in.atime_ns = st->atime_ns;
    }
    if (mask & DENFS_SET_MTIME) {
        in.mtime = st->mtime;
        in.mtime_ns = st->mtime_ns;
    }
    if (mask & DENFS_SET_SIZE) {
        if (S_ISDIR(in.mode)) return -EISDIR;
        if (!S_ISREG(in.mode)) return -EINVAL;
        if ((r = truncate_inode(fs, ino, &in, st->size))) return r;
        if (!(mask & DENFS_SET_MTIME)) stamp(fs, &in.mtime, &in.mtime_ns);
    }
    stamp(fs, &in.ctime, &in.ctime_ns);
    if ((r = inode_put(fs, ino, &in))) return r;
    return maybe_commit_dirty(fs);
}

static int make_node(denfs *fs, uint64_t dir, const char *name, uint32_t mode, const char *target, uint64_t *out) {
    int r = check_rw(fs);
    if (r) return r;
    if ((r = check_name(name))) return r;
    dinode d;
    if ((r = inode_get(fs, dir, &d))) return r;
    if (!S_ISDIR(d.mode)) return -ENOTDIR;
    if (d.nlink == 0) return -ENOENT;
    uint64_t existing;
    r = dir_lookup(fs, dir, name, &existing, NULL);
    if (r == 0) return -EEXIST;
    if (r != -ENOENT) return r;
    if (target && strlen(target) > max_item(fs)) return -ENAMETOOLONG;

    uint64_t ino = fs->next_ino++;
    fs->sb_dirty = true;
    dinode in = {.mode = mode, .nlink = S_ISDIR(mode) ? 2 : 1, .parent = dir};
    stamp(fs, &in.mtime, &in.mtime_ns);
    in.atime = in.ctime = in.btime = in.mtime;
    in.atime_ns = in.ctime_ns = in.btime_ns = in.mtime_ns;
    if (target) in.size = strlen(target);
    uint8_t buf[DINODE_SIZE];
    inode_encode(buf, &in);
    if ((r = bt_insert(fs, &(dkey){ino, T_INODE, 0}, buf, DINODE_SIZE))) return r;
    if (target && (r = bt_insert(fs, &(dkey){ino, T_SYMLINK, 0}, target, (uint32_t)strlen(target)))) return r;
    if ((r = dir_add(fs, dir, name, ino, mode))) {
        inode_destroy(fs, ino);
        return r;
    }
    d.mtime = d.ctime = in.mtime;
    d.mtime_ns = d.ctime_ns = in.mtime_ns;
    if (S_ISDIR(mode)) d.nlink++;
    if ((r = inode_put(fs, dir, &d))) return r;
    if (out) *out = ino;
    return maybe_commit_dirty(fs);
}

int denfs_create(denfs *fs, uint64_t dir, const char *name, uint32_t mode, uint64_t *ino) {
    return make_node(fs, dir, name, S_IFREG | (mode & 07777), NULL, ino);
}

int denfs_mkdir(denfs *fs, uint64_t dir, const char *name, uint32_t mode, uint64_t *ino) {
    return make_node(fs, dir, name, S_IFDIR | (mode & 07777), NULL, ino);
}

int denfs_symlink(denfs *fs, uint64_t dir, const char *name, const char *target, uint64_t *ino) {
    if (!*target) return -EINVAL;
    return make_node(fs, dir, name, S_IFLNK | 0777, target, ino);
}

int denfs_readlink(denfs *fs, uint64_t ino, char *buf, size_t size) {
    if (size == 0) return -EINVAL;
    uint32_t len;
    int r = bt_get(fs, &(dkey){ino, T_SYMLINK, 0}, buf, (uint32_t)(size - 1), &len);
    if (r == -ENOENT) return -EINVAL;
    if (r) return r;
    buf[len < size - 1 ? len : size - 1] = 0;
    return 0;
}

// Remove `name` (inode ino, mode) from dir and drop the inode.
static int remove_entry(denfs *fs, uint64_t dir, const char *name, uint64_t ino, const dinode *in) {
    int r;
    if ((r = dir_remove(fs, dir, name))) return r;
    dinode d;
    if ((r = inode_get(fs, dir, &d))) return r;
    stamp(fs, &d.mtime, &d.mtime_ns);
    d.ctime = d.mtime;
    d.ctime_ns = d.mtime_ns;
    if (S_ISDIR(in->mode)) d.nlink--;
    if ((r = inode_put(fs, dir, &d))) return r;
    if (S_ISDIR(in->mode)) return inode_destroy(fs, ino);
    return inode_unlinked(fs, ino);
}

int denfs_unlink(denfs *fs, uint64_t dir, const char *name) {
    int r = check_rw(fs);
    if (r) return r;
    if ((r = check_name(name))) return r;
    uint64_t ino;
    dinode in;
    if ((r = dir_lookup(fs, dir, name, &ino, NULL))) return r;
    if ((r = inode_get(fs, ino, &in))) return r;
    if (S_ISDIR(in.mode)) return -EISDIR;
    if ((r = remove_entry(fs, dir, name, ino, &in))) return r;
    return maybe_commit_dirty(fs);
}

int denfs_rmdir(denfs *fs, uint64_t dir, const char *name) {
    int r = check_rw(fs);
    if (r) return r;
    if (!strcmp(name, ".")) return -EINVAL;
    if (!strcmp(name, "..")) return -ENOTEMPTY;
    if ((r = check_name(name))) return r;
    uint64_t ino;
    dinode in;
    if ((r = dir_lookup(fs, dir, name, &ino, NULL))) return r;
    if ((r = inode_get(fs, ino, &in))) return r;
    if (!S_ISDIR(in.mode)) return -ENOTDIR;
    if ((r = dir_empty(fs, ino))) return r;
    if ((r = remove_entry(fs, dir, name, ino, &in))) return r;
    return maybe_commit_dirty(fs);
}

int denfs_rename(denfs *fs, uint64_t odir, const char *oname, uint64_t ndir, const char *nname, int flags) {
    int r = check_rw(fs);
    if (r) return r;
    if ((r = check_name(oname)) || (r = check_name(nname))) return r;
    uint64_t ino;
    dinode in, nd;
    if ((r = dir_lookup(fs, odir, oname, &ino, NULL))) return r;
    if ((r = inode_get(fs, ino, &in))) return r;
    if ((r = inode_get(fs, ndir, &nd))) return r;
    if (!S_ISDIR(nd.mode)) return -ENOTDIR;
    if (odir == ndir && !strcmp(oname, nname)) return 0;
    if (S_ISDIR(in.mode)) {
        // Can't move a directory into itself
        for (uint64_t a = ndir;;) {
            if (a == ino) return -EINVAL;
            if (a == DENFS_ROOT_INO) break;
            dinode ai;
            if ((r = inode_get(fs, a, &ai))) return r;
            a = ai.parent;
        }
    }
    uint64_t dino;
    r = dir_lookup(fs, ndir, nname, &dino, NULL);
    if (r == 0) {
        if (flags & DENFS_RENAME_NOREPLACE) return -EEXIST;
        if (dino == ino) return 0;
        dinode din;
        if ((r = inode_get(fs, dino, &din))) return r;
        if (S_ISDIR(in.mode) && !S_ISDIR(din.mode)) return -ENOTDIR;
        if (!S_ISDIR(in.mode) && S_ISDIR(din.mode)) return -EISDIR;
        if (S_ISDIR(din.mode) && (r = dir_empty(fs, dino))) return r;
        if ((r = remove_entry(fs, ndir, nname, dino, &din))) return r;
    } else if (r != -ENOENT) {
        return r;
    }
    if ((r = dir_remove(fs, odir, oname))) return r;
    if ((r = dir_add(fs, ndir, nname, ino, in.mode))) return r;
    int64_t t;
    uint32_t tns;
    stamp(fs, &t, &tns);
    in.parent = ndir;
    in.ctime = t;
    in.ctime_ns = tns;
    if ((r = inode_put(fs, ino, &in))) return r;
    dinode od;
    if ((r = inode_get(fs, odir, &od))) return r;
    od.mtime = od.ctime = t;
    od.mtime_ns = od.ctime_ns = tns;
    if (S_ISDIR(in.mode) && odir != ndir) od.nlink--;
    if ((r = inode_put(fs, odir, &od))) return r;
    if ((r = inode_get(fs, ndir, &nd))) return r;
    nd.mtime = nd.ctime = t;
    nd.mtime_ns = nd.ctime_ns = tns;
    if (S_ISDIR(in.mode) && odir != ndir) nd.nlink++;
    if ((r = inode_put(fs, ndir, &nd))) return r;
    return maybe_commit_dirty(fs);
}

int denfs_readdir(denfs *fs, uint64_t dir, uint64_t cookie, denfs_readdir_cb cb, void *ctx) {
    dinode in;
    int r = inode_get(fs, dir, &in);
    if (r) return r;
    if (!S_ISDIR(in.mode)) return -ENOTDIR;
    uint64_t item_off = cookie & ~0xFFULL;
    unsigned skip = (unsigned)(cookie & 0xFF);
    dpath p;
    r = bt_seek(fs, &(dkey){dir, T_DIRENT, item_off}, &p);
    char name[DENFS_NAME_MAX + 1];
    while (r == 0) {
        dkey k;
        li_key(p.n[0], p.slot[0], &k);
        if (k.obj != dir || k.type != T_DIRENT) break;
        uint32_t len;
        const uint8_t *d = li_data(p.n[0], p.slot[0], &len), *end = d + len;
        dentry e;
        unsigned j = 0;
        bool stop = false;
        for (; (d = dentry_next(d, end, &e)); j++) {
            if (k.off == item_off && j < skip) continue;
            memcpy(name, e.name, e.namelen);
            name[e.namelen] = 0;
            if (cb(ctx, name, e.ino, e.mode, k.off + j + 1)) {
                stop = true;
                break;
            }
        }
        if (stop) break;
        r = bt_next(fs, &p);
    }
    path_release(fs, &p);
    return r < 0 ? r : 0;
}

// ---- File API ----------------------------------------------------------------------

int denfs_open(denfs *fs, uint64_t ino) {
    for (size_t i = 0; i < fs->nopen; i++)
        if (fs->open[i].ino == ino) {
            fs->open[i].count++;
            return 0;
        }
    if (fs->nopen == fs->cap_open) {
        size_t cap = fs->cap_open ? fs->cap_open * 2 : 16;
        openent *o = d_realloc(fs->open, cap * sizeof(*o));
        if (!o) return -ENOMEM;
        fs->open = o;
        fs->cap_open = cap;
    }
    fs->open[fs->nopen].ino = ino;
    fs->open[fs->nopen].count = 1;
    fs->nopen++;
    return 0;
}

int denfs_release(denfs *fs, uint64_t ino) {
    for (size_t i = 0; i < fs->nopen; i++) {
        if (fs->open[i].ino != ino) continue;
        if (--fs->open[i].count) return 0;
        fs->open[i] = fs->open[--fs->nopen];
        if (fs->ro || fs->failed) return 0;
        dinode in;
        int r = inode_get(fs, ino, &in);
        if (r == 0 && in.nlink == 0 && !S_ISDIR(in.mode)) {
            r = inode_destroy(fs, ino);
            if (r == 0) r = maybe_commit_dirty(fs);
        }
        return r == -ENOENT ? 0 : r;
    }
    return 0;
}

long denfs_read(denfs *fs, uint64_t ino, uint64_t off, void *buf, size_t len) {
    dinode in;
    int r = inode_get(fs, ino, &in);
    if (r) return r;
    if (S_ISDIR(in.mode)) return -EISDIR;
    if (off >= in.size) return 0;
    if (len > in.size - off) len = (size_t)(in.size - off);
    uint8_t *out = buf;
    size_t done = 0;
    while (done < len) {
        uint64_t pos = off + done, idx = pos / DENFS_CHUNK_SIZE;
        uint32_t coff = (uint32_t)(pos % DENFS_CHUNK_SIZE);
        size_t n = DENFS_CHUNK_SIZE - coff;
        if (n > len - done) n = len - done;
        wchunk *w = wc_find(fs, ino, idx);
        const uint8_t *src;
        if (w) {
            // Past the buffer's len (the file goes on, but nothing was written there) reads zeros
            size_t have = w->len > coff ? w->len - coff : 0;
            if (have < n) {
                memcpy(out + done, w->buf + coff, have);
                memset(out + done + have, 0, n - have);
                done += n;
                continue;
            }
            src = w->buf;
        } else {
            uint32_t clen;
            if ((r = chunk_get(fs, ino, idx, &src, &clen))) return done ? (long)done : r;
        }
        memcpy(out + done, src + coff, n);
        done += n;
    }
    return (long)done;
}

void denfs_prefetch(denfs *fs, uint64_t ino, uint64_t off) {
    uint64_t idx = off / DENFS_CHUNK_SIZE;
    if (wc_find(fs, ino, idx)) return;
    uint8_t item[CHUNK_ITEM_MAX];
    dchunk c;
    if (chunk_item(fs, ino, idx, item, &c) || c.len > DENFS_CHUNK_SIZE || (c.flags & CHUNK_INLINE)) return;
    rchunk *e;
    (void)rc_load(fs, ino, idx, &c, &e);
}

int denfs_writeback(denfs *fs, int max) {
    if (fs->ro || fs->failed) return 0;
    int n = 0;
    for (size_t i = 0; i < fs->nwc && n < max; i++) {
        wchunk *w = &fs->wc[i];
        if (!w->used || !w->dirty || w->len != DENFS_CHUNK_SIZE) continue;
        int r = wc_flush(fs, w);
        if (r) return r;
        n++;
    }
    int r = n ? maybe_commit_dirty(fs) : 0;
    return r ? r : n;
}

int denfs_wb_begin(denfs *fs) {
    if (fs->ro || fs->failed || fs->wb.active) return 0;
    wchunk *w = NULL;
    for (size_t i = 0; i < fs->nwc; i++) {
        wchunk *x = &fs->wc[i];
        if (x->used && x->dirty && x->len == DENFS_CHUNK_SIZE && (!w || x->lru < w->lru)) w = x;
    }
    if (!w) return 0;
    dchunk c = {.gen = fs->txn, .len = DENFS_CHUNK_SIZE};
    int r = alloc_data(fs, DENFS_CHUNK_SIZE / fs->bs, c.frag, &c.nfrag);
    if (r) return r;
    fs->wb.data = w->buf; // shared until the chunk changes (wc_unshare)
    fs->wb.active = true;
    fs->wb.stale = false;
    fs->wb.ino = w->ino;
    fs->wb.idx = w->idx;
    fs->wb.w = w;
    fs->wb.lru = w->lru;
    fs->wb.devgen = fs->devgen;
    fs->wb.bs = fs->bs;
    fs->wb.c = c;
    fs->wb.ndevs = fs->ndevs;
    for (int i = 0; i < fs->ndevs; i++) {
        fs->wb.dev[i] = fs->devs[i].dev;
        fs->wb.use[i] = fs->devs[i].present;
        fs->wb.failed[i] = false;
    }
    w->wb = true;
    return 1;
}

void denfs_wb_io(denfs *fs) {
    // Only what begin set up, and nothing the lock guards
    const uint8_t *buf = fs->wb.data;
    const dchunk *c = &fs->wb.c;
    fs->wb.c.csum = denfs_xxh64(buf, c->len, 0);
    for (int f = 0; f < c->nfrag; f++) {
        uint64_t off = c->frag[f].addr * fs->wb.bs;
        size_t len = (size_t)c->frag[f].nblocks * fs->wb.bs;
        bool started[DENFS_MAX_DEVS] = {0};
        for (int i = 0; i < fs->wb.ndevs; i++) {
            const denfs_dev *d = &fs->wb.dev[i];
            if (!fs->wb.use[i] || fs->wb.failed[i] || !d->ops->write_start || !d->ops->write_wait) continue;
            if (d->ops->write_start(d->ctx, off, buf, len) < 0)
                fs->wb.failed[i] = true;
            else
                started[i] = true;
        }
        for (int i = 0; i < fs->wb.ndevs; i++) {
            const denfs_dev *d = &fs->wb.dev[i];
            if (!fs->wb.use[i] || fs->wb.failed[i] || started[i]) continue;
            if (d->ops->write(d->ctx, off, buf, len) < 0) fs->wb.failed[i] = true;
        }
        for (int i = 0; i < fs->wb.ndevs; i++)
            if (started[i] && fs->wb.dev[i].ops->write_wait(fs->wb.dev[i].ctx) < 0) fs->wb.failed[i] = true;
        buf += len;
    }
}

int denfs_wb_end(denfs *fs) {
    if (!fs->wb.active) return 0;
    fs->wb.active = false;
    wchunk *w = fs->wb.w;
    w->wb = false;
    bool keep = !fs->wb.stale && fs->wb.devgen == fs->devgen;
    if (fs->wb.devgen == fs->devgen) {
        // As io_write would have: carry on without a member that failed
        for (int i = 0; i < fs->wb.ndevs; i++) {
            if (!fs->wb.failed[i]) continue;
            fs->devs[i].write_errors++;
            io_fail_dev(fs, i, "write error");
        }
    }
    int r = 0;
    if (keep && !fs->ro && !fs->failed) {
        uint8_t olditem[CHUNK_ITEM_MAX], item[CHUNK_ITEM_MAX];
        dchunk old;
        r = chunk_item(fs, fs->wb.ino, fs->wb.idx, olditem, &old);
        bool had = r == 0;
        if (r == -ENOENT) r = 0;
        if (r == 0) {
            fs->wb.c.gen = fs->txn;
            uint32_t ilen = chunk_encode(item, &fs->wb.c, fs->wb.data);
            r = bt_put(fs, &(dkey){fs->wb.ino, T_CHUNK, fs->wb.idx}, item, ilen);
        }
        if (r == 0) {
            if (had) chunk_free_blocks(fs, &old);
            if (w->used && w->ino == fs->wb.ino && w->idx == fs->wb.idx && w->lru == fs->wb.lru) w->dirty = false;
            return maybe_commit_dirty(fs);
        }
    }
    chunk_free_blocks(fs, &fs->wb.c);
    return r;
}

long denfs_write(denfs *fs, uint64_t ino, uint64_t off, const void *buf, size_t len) {
    int r = check_rw(fs);
    if (r) return r;
    dinode in;
    if ((r = inode_get(fs, ino, &in))) return r;
    if (!S_ISREG(in.mode)) return S_ISDIR(in.mode) ? -EISDIR : -EINVAL;
    if (off + len < off) return -EFBIG;
    const uint8_t *src = buf;
    size_t done = 0;
    while (done < len) {
        uint64_t pos = off + done, idx = pos / DENFS_CHUNK_SIZE;
        uint32_t coff = (uint32_t)(pos % DENFS_CHUNK_SIZE);
        uint32_t n = DENFS_CHUNK_SIZE - coff;
        if (n > len - done) n = (uint32_t)(len - done);
        wchunk *w;
        if ((r = wc_get(fs, ino, idx, coff, n, &w))) break;
        if (coff > w->len) memset(w->buf + w->len, 0, coff - w->len); // a hole
        memcpy(w->buf + coff, src + done, n);
        if (coff + n > w->len) w->len = coff + n;
        w->dirty = true;
        done += n;
    }
    if (done == 0) return r;
    if (off + done > in.size) in.size = off + done;
    stamp(fs, &in.mtime, &in.mtime_ns);
    in.ctime = in.mtime;
    in.ctime_ns = in.mtime_ns;
    int r2 = inode_put(fs, ino, &in);
    if (r2 == 0) r2 = maybe_commit_dirty(fs);
    return r2 ? r2 : (long)done;
}

int denfs_fsync(denfs *fs, uint64_t ino) {
    (void)ino;
    return commit(fs);
}
