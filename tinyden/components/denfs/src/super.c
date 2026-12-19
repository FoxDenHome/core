// Formatting, mounting, committing, and member management.
#include "denfs_int.h"

#include <stdio.h>

// ---- Member header (block 0) ---------------------------------------------------

typedef struct devhdr {
    uint32_t bs;
    uint8_t fs_uuid[16], dev_uuid[16];
    uint64_t total_blocks;
    int64_t created;
    char label[32];
} devhdr;

static void devhdr_encode(uint8_t *p, const devhdr *h) {
    memset(p, 0, HDR_BYTES);
    memcpy(p, DEV_MAGIC, 8);
    st32(p + 8, DENFS_VERSION);
    st32(p + 12, h->bs);
    memcpy(p + 16, h->fs_uuid, 16);
    memcpy(p + 32, h->dev_uuid, 16);
    st64(p + 48, h->total_blocks);
    st64(p + 56, (uint64_t)h->created);
    memcpy(p + 64, h->label, 32);
    st64(p + HDR_BYTES - 8, denfs_xxh64(p, HDR_BYTES - 8, 0));
}

static int devhdr_decode(const uint8_t *p, devhdr *h) {
    if (memcmp(p, DEV_MAGIC, 8) != 0) return -EINVAL;
    if (ld64(p + HDR_BYTES - 8) != denfs_xxh64(p, HDR_BYTES - 8, 0)) return -EIO;
    if (ld32(p + 8) != DENFS_VERSION) return -EPROTONOSUPPORT;
    h->bs = ld32(p + 12);
    memcpy(h->fs_uuid, p + 16, 16);
    memcpy(h->dev_uuid, p + 32, 16);
    h->total_blocks = ld64(p + 48);
    h->created = (int64_t)ld64(p + 56);
    memcpy(h->label, p + 64, 32);
    h->label[31] = 0;
    if (h->bs < 4096 || h->bs > 32768 || (h->bs & (h->bs - 1))) return -EINVAL;
    return 0;
}

// ---- Superblock ------------------------------------------------------------------

typedef struct sbdev {
    uint8_t uuid[16];
    int state;
    uint64_t since_gen;
} sbdev;

typedef struct superblock {
    uint32_t bs;
    uint8_t fs_uuid[16];
    uint64_t gen, root_addr, root_csum;
    int root_level, ndevs;
    uint64_t total_blocks, next_ino, free_blocks;
    int64_t commit_time;
    char label[32];
    sbdev devs[DENFS_MAX_DEVS];
} superblock;

static void sb_encode(uint8_t *p, const superblock *s) {
    memset(p, 0, HDR_BYTES);
    memcpy(p, SB_MAGIC, 8);
    st32(p + 8, DENFS_VERSION);
    st32(p + 12, s->bs);
    memcpy(p + 16, s->fs_uuid, 16);
    st64(p + 32, s->gen);
    st64(p + 40, s->root_addr);
    st64(p + 48, s->root_csum);
    p[56] = (uint8_t)s->root_level;
    p[57] = (uint8_t)s->ndevs;
    st64(p + 64, s->total_blocks);
    st64(p + 72, s->next_ino);
    st64(p + 80, (uint64_t)s->commit_time);
    memcpy(p + 88, s->label, 32);
    for (int i = 0; i < DENFS_MAX_DEVS; i++) {
        uint8_t *d = p + 120 + i * 32;
        memcpy(d, s->devs[i].uuid, 16);
        d[16] = (uint8_t)s->devs[i].state;
        st64(d + 24, s->devs[i].since_gen);
    }
    st64(p + 248, s->free_blocks);
    st64(p + HDR_BYTES - 8, denfs_xxh64(p, HDR_BYTES - 8, 0));
}

static int sb_decode(const uint8_t *p, superblock *s) {
    if (memcmp(p, SB_MAGIC, 8) != 0) return -EINVAL;
    if (ld64(p + HDR_BYTES - 8) != denfs_xxh64(p, HDR_BYTES - 8, 0)) return -EIO;
    if (ld32(p + 8) != DENFS_VERSION) return -EPROTONOSUPPORT;
    s->bs = ld32(p + 12);
    memcpy(s->fs_uuid, p + 16, 16);
    s->gen = ld64(p + 32);
    s->root_addr = ld64(p + 40);
    s->root_csum = ld64(p + 48);
    s->root_level = p[56];
    s->ndevs = p[57];
    s->total_blocks = ld64(p + 64);
    s->next_ino = ld64(p + 72);
    s->commit_time = (int64_t)ld64(p + 80);
    memcpy(s->label, p + 88, 32);
    s->label[31] = 0;
    for (int i = 0; i < DENFS_MAX_DEVS; i++) {
        const uint8_t *d = p + 120 + i * 32;
        memcpy(s->devs[i].uuid, d, 16);
        s->devs[i].state = d[16];
        s->devs[i].since_gen = ld64(d + 24);
    }
    s->free_blocks = ld64(p + 248);
    if (s->ndevs < 1 || s->ndevs > DENFS_MAX_DEVS || s->root_level >= MAX_LEVELS) return -EINVAL;
    return 0;
}

// Newest valid superblock on one member. 1 if there is none.
static int read_best_sb(denfs_dev *dev, uint32_t bs, const uint8_t *fs_uuid, uint8_t *buf, superblock *best) {
    int found = 0;
    for (int i = 0; i < SB_SLOTS; i++) {
        if (dev->ops->read(dev->ctx, (uint64_t)(1 + i) * bs, buf, bs) < 0) continue;
        superblock s;
        if (sb_decode(buf, &s) < 0) continue;
        if (memcmp(s.fs_uuid, fs_uuid, 16) != 0 || s.bs != bs) continue;
        if (!found || s.gen > best->gen) *best = s;
        found = 1;
    }
    return found ? 0 : 1;
}

static void fill_sb(denfs *fs, superblock *s) {
    memset(s, 0, sizeof(*s));
    s->bs = fs->bs;
    memcpy(s->fs_uuid, fs->fs_uuid, 16);
    s->gen = fs->txn;
    s->root_addr = fs->root_addr;
    s->root_csum = fs->root_csum;
    s->root_level = fs->root_level;
    s->ndevs = fs->ndevs;
    s->total_blocks = fs->total_blocks;
    s->next_ino = fs->next_ino;
    s->free_blocks = fs->free_blocks;
    s->commit_time = now_s(fs, NULL);
    memcpy(s->label, fs->label, 32);
    for (int i = 0; i < fs->ndevs; i++) {
        memcpy(s->devs[i].uuid, fs->devs[i].uuid, 16);
        s->devs[i].state = fs->devs[i].state;
        s->devs[i].since_gen = fs->devs[i].since_gen;
    }
}

// ---- mkfs ---------------------------------------------------------------------------

static int write_member_header(denfs_dev *dev, uint32_t bs, const devhdr *h, uint8_t *blk) {
    memset(blk, 0, bs);
    devhdr_encode(blk, h);
    int r = dev->ops->write(dev->ctx, 0, blk, bs);
    if (r < 0) return r;
    memset(blk, 0, bs);
    for (int i = 0; i < SB_SLOTS; i++)
        if ((r = dev->ops->write(dev->ctx, (uint64_t)(1 + i) * bs, blk, bs)) < 0) return r;
    return 0;
}

int fs_make_root(denfs *fs);

int denfs_mkfs(denfs_dev *devs, int ndevs, const denfs_env *env, const denfs_mkfs_opts *opts) {
    if (ndevs < 1 || ndevs > DENFS_MAX_DEVS || !env->random) return -EINVAL;
    uint64_t minsize = devs[0].size;
    for (int i = 1; i < ndevs; i++)
        if (devs[i].size < minsize) minsize = devs[i].size;
    uint32_t bs = opts && opts->block_size ? opts->block_size : 4096;
    if (!(opts && opts->block_size))
        while (minsize / bs > (32ULL << 20) && bs < 32768) bs <<= 1; // bitmap <= 4 MiB
    if (bs < 4096 || bs > 32768 || (bs & (bs - 1))) return -EINVAL;
    uint64_t total = minsize / bs;
    if (total < FIRST_DATA_BLOCK + 256) return -ENOSPC;

    devhdr h = {.bs = bs, .total_blocks = total};
    env->random(env->ctx, h.fs_uuid, 16);
    h.created = env->now ? env->now(env->ctx, NULL) : 0;
    if (opts && opts->label) snprintf(h.label, sizeof(h.label), "%s", opts->label);

    uint8_t *blk = d_calloc(1, bs);
    if (!blk) return -ENOMEM;
    superblock sb = {.bs = bs, .gen = 1, .root_addr = FIRST_DATA_BLOCK, .ndevs = ndevs, .total_blocks = total,
                     .next_ino = FIRST_INO, .commit_time = h.created};
    memcpy(sb.fs_uuid, h.fs_uuid, 16);
    memcpy(sb.label, h.label, 32);
    int r = 0;
    for (int i = 0; i < ndevs && r == 0; i++) {
        env->random(env->ctx, h.dev_uuid, 16);
        memcpy(sb.devs[i].uuid, h.dev_uuid, 16);
        sb.devs[i].state = DENFS_DEV_ACTIVE;
        r = write_member_header(&devs[i], bs, &h, blk);
    }
    // Empty root leaf
    memset(blk, 0, bs);
    st32(blk, NODE_MAGIC);
    st64(blk + 8, 1);
    st64(blk + 16, FIRST_DATA_BLOCK);
    st32(blk + 24, bs);
    sb.root_csum = denfs_xxh64(blk, bs, 0);
    for (int i = 0; i < ndevs && r == 0; i++) r = devs[i].ops->write(devs[i].ctx, (uint64_t)FIRST_DATA_BLOCK * bs, blk, bs);
    memset(blk, 0, bs);
    sb_encode(blk, &sb);
    for (int i = 0; i < ndevs && r == 0; i++) {
        r = devs[i].ops->write(devs[i].ctx, (uint64_t)(1 + sb.gen % SB_SLOTS) * bs, blk, bs);
        if (r == 0 && devs[i].ops->flush) r = devs[i].ops->flush(devs[i].ctx);
    }
    free(blk);
    if (r < 0) return r;

    denfs *fs;
    denfs_mount_opts mo = {0};
    if ((r = denfs_mount(devs, ndevs, env, &mo, &fs))) return r;
    r = fs_make_root(fs);
    if (r == 0) r = commit(fs);
    int r2 = denfs_unmount(fs);
    return r ? r : r2;
}

// ---- mount ------------------------------------------------------------------------

static int mark_cb(denfs *fs, dnode *n, int level, void *ctx) {
    (void)ctx;
    if (alloc_test(fs, n->addr)) {
        dlog(fs, DENFS_LOG_ERR, "metadata block %llu is referenced twice", (unsigned long long)n->addr);
        return -EUCLEAN;
    }
    alloc_mark(fs, n->addr, 1);
    if (level > 0) return 0;
    for (int i = 0; i < n_nitems(n); i++) {
        dkey k;
        li_key(n, i, &k);
        if (k.type != T_CHUNK) continue;
        uint32_t len;
        uint8_t *d = li_data(n, i, &len);
        dchunk c;
        chunk_decode(d, len, &c);
        for (int f = 0; f < c.nfrag; f++) {
            if (c.frag[f].addr + c.frag[f].nblocks > fs->total_blocks || c.frag[f].addr < FIRST_DATA_BLOCK) {
                dlog(fs, DENFS_LOG_ERR, "inode %llu chunk %llu points outside the disk", (unsigned long long)k.obj,
                     (unsigned long long)k.off);
                return -EUCLEAN;
            }
            for (uint64_t b = c.frag[f].addr; b < c.frag[f].addr + c.frag[f].nblocks; b++) {
                if (alloc_test(fs, b)) {
                    dlog(fs, DENFS_LOG_ERR, "data block %llu is referenced twice", (unsigned long long)b);
                    return -EUCLEAN;
                }
            }
            alloc_mark(fs, c.frag[f].addr, c.frag[f].nblocks);
        }
    }
    return 0;
}

static void fs_free(denfs *fs) {
    cache_destroy(fs);
    if (fs->wc)
        for (size_t i = 0; i < fs->nwc; i++) free(fs->wc[i].buf);
    free(fs->wc);
    if (fs->rc)
        for (size_t i = 0; i < fs->nrc; i++) free(fs->rc[i].buf);
    free(fs->rc);
    free(fs->bitmap);
    free(fs->pending);
    free(fs->open);
    free(fs->scratch);
    free(fs->scratch2);
    free(fs->wb.spare);
    free(fs->nodetmp);
    free(fs);
}

int denfs_mount(denfs_dev *devs, int ndevs, const denfs_env *env, const denfs_mount_opts *opts, denfs **out) {
    if (ndevs < 1 || ndevs > DENFS_MAX_DEVS) return -EINVAL;
    denfs *fs = d_calloc(1, sizeof(*fs));
    if (!fs) return -ENOMEM;
    fs->env = *env;
    if (opts) fs->opts = *opts;
    if (!fs->opts.cache_nodes) fs->opts.cache_nodes = 256;
    if (!fs->opts.wcache_chunks) fs->opts.wcache_chunks = 8;
    if (!fs->opts.rcache_chunks) fs->opts.rcache_chunks = 4;
    if (!fs->opts.max_dirty_nodes) fs->opts.max_dirty_nodes = 1024;

    int r = 0;
    uint8_t *buf = d_malloc(32768);
    if (!buf) {
        free(fs);
        return -ENOMEM;
    }
    devhdr hdr[DENFS_MAX_DEVS];
    superblock best_per[DENFS_MAX_DEVS];
    bool usable[DENFS_MAX_DEVS] = {0};
    int ref = -1;
    for (int i = 0; i < ndevs; i++) {
        if ((r = devs[i].ops->read(devs[i].ctx, 0, buf, 4096)) < 0 || (r = devhdr_decode(buf, &hdr[i])) < 0) {
            dlog(fs, DENFS_LOG_WARN, "%s: no denfs member header (%d)", devs[i].name, r);
            continue;
        }
        if (ref >= 0 && (memcmp(hdr[i].fs_uuid, hdr[ref].fs_uuid, 16) != 0 || hdr[i].bs != hdr[ref].bs)) {
            dlog(fs, DENFS_LOG_WARN, "%s belongs to a different filesystem; ignoring it", devs[i].name);
            continue;
        }
        if (devs[i].size / hdr[i].bs < hdr[i].total_blocks) {
            dlog(fs, DENFS_LOG_WARN, "%s is smaller than the filesystem; ignoring it", devs[i].name);
            continue;
        }
        if (read_best_sb(&devs[i], hdr[i].bs, hdr[i].fs_uuid, buf, &best_per[i]) != 0) {
            dlog(fs, DENFS_LOG_WARN, "%s: no valid superblock", devs[i].name);
            continue;
        }
        usable[i] = true;
        if (ref < 0 || best_per[i].gen > best_per[ref].gen) ref = i;
    }
    free(buf);
    if (ref < 0) {
        free(fs);
        return -ENODEV;
    }
    // Members that are fine but from an older filesystem with the same UUID
    // can't happen; members with a newer one were already picked as ref.
    superblock *sb = &best_per[ref];
    fs->bs = sb->bs;
    fs->total_blocks = sb->total_blocks;
    memcpy(fs->fs_uuid, sb->fs_uuid, 16);
    memcpy(fs->label, sb->label, 32);
    fs->gen = sb->gen;
    fs->txn = sb->gen + 1;
    fs->root_addr = sb->root_addr;
    fs->root_csum = sb->root_csum;
    fs->root_level = sb->root_level;
    fs->next_ino = sb->next_ino;
    fs->ndevs = sb->ndevs;
    fs->last_commit = sb->commit_time;

    bool unexpected_missing = false;
    for (int s = 0; s < fs->ndevs; s++) {
        fsdev *d = &fs->devs[s];
        memcpy(d->uuid, sb->devs[s].uuid, 16);
        d->state = sb->devs[s].state;
        d->since_gen = sb->devs[s].since_gen;
        if (d->state == DENFS_DEV_EMPTY) continue;
        int found = -1;
        for (int i = 0; i < ndevs; i++)
            if (usable[i] && memcmp(hdr[i].dev_uuid, d->uuid, 16) == 0) found = i;
        if (found < 0) {
            snprintf(d->dev.name, sizeof(d->dev.name), "member%d", s);
            if (d->state == DENFS_DEV_ACTIVE || d->state == DENFS_DEV_RESILVER) {
                dlog(fs, DENFS_LOG_WARN, "member %d is missing", s);
                if (d->state == DENFS_DEV_ACTIVE) unexpected_missing = true;
                d->state = DENFS_DEV_MISSING;
                d->since_gen = fs->gen;
                fs->sb_dirty = true;
            }
            continue;
        }
        usable[found] = false; // claimed
        d->dev = devs[found];
        d->dev_gen = best_per[found].gen;
        d->present = true;
        if (d->dev_gen < fs->gen) {
            if (d->state == DENFS_DEV_MISSING && d->dev_gen > d->since_gen) {
                dlog(fs, DENFS_LOG_ERR,
                     "member %d (%s) was written after it left the mirror (gen %llu > %llu); ignoring it. "
                     "Use `denfs replace` to wipe and resilver it.",
                     s, d->dev.name, (unsigned long long)d->dev_gen, (unsigned long long)d->since_gen);
                d->present = false;
                d->diverged = true;
                continue;
            }
            if (d->state == DENFS_DEV_MISSING || (d->state == DENFS_DEV_ACTIVE && d->dev_gen + 1 < fs->gen)) {
                dlog(fs, DENFS_LOG_WARN, "member %d (%s) is behind (gen %llu < %llu); resilvering it", s, d->dev.name,
                     (unsigned long long)d->dev_gen, (unsigned long long)fs->gen);
                d->state = DENFS_DEV_RESILVER;
                fs->sb_dirty = true;
            }
        } else if (d->state == DENFS_DEV_MISSING) {
            d->state = DENFS_DEV_RESILVER;
            fs->sb_dirty = true;
        }
    }
    for (int i = 0; i < ndevs; i++)
        if (usable[i]) dlog(fs, DENFS_LOG_WARN, "%s is not a member of this filesystem; ignoring it", devs[i].name);

    fs->ro = fs->opts.readonly;
    if (unexpected_missing && !fs->opts.allow_degraded && !fs->ro) {
        dlog(fs, DENFS_LOG_ERR, "a member is missing: mounting read-only (allow degraded mode to write)");
        fs->ro = true;
    }

    fs->scratch = d_malloc(DENFS_CHUNK_SIZE);
    fs->scratch2 = d_malloc(DENFS_CHUNK_SIZE);
    fs->wb.spare = d_malloc(DENFS_CHUNK_SIZE);
    fs->nodetmp = d_malloc(fs->bs);
    fs->nwc = fs->opts.wcache_chunks;
    fs->wc = d_calloc(fs->nwc, sizeof(wchunk));
    fs->nrc = fs->opts.rcache_chunks;
    fs->rc = d_calloc(fs->nrc, sizeof(rchunk));
    if (!fs->scratch || !fs->scratch2 || !fs->wb.spare || !fs->nodetmp || !fs->wc || !fs->rc) r = -ENOMEM;
    for (size_t i = 0; r == 0 && i < fs->nwc; i++)
        if (!(fs->wc[i].buf = d_malloc(DENFS_CHUNK_SIZE))) r = -ENOMEM;
    for (size_t i = 0; r == 0 && i < fs->nrc; i++)
        if (!(fs->rc[i].buf = d_malloc(DENFS_CHUNK_SIZE))) r = -ENOMEM;
    if (r == 0) r = alloc_init(fs);
    if (r == 0) r = cache_init(fs);
    if (r == 0) {
        r = bt_walk(fs, mark_cb, NULL);
        if (r) dlog(fs, DENFS_LOG_ERR, "reading the tree failed (%d)", r);
    }
    if (r == 0 && !fs->ro) r = fs_process_orphans(fs);
    if (r == 0 && !fs->ro && (fs->sb_dirty || fs->ndirty)) r = commit(fs);
    if (r) {
        fs_free(fs);
        return r;
    }
    if (!fs->ro)
        for (int s = 0; s < fs->ndevs; s++)
            if (fs->devs[s].present && fs->devs[s].state == DENFS_DEV_RESILVER) {
                denfs_scrub_start(fs);
                break;
            }
    dlog(fs, DENFS_LOG_INFO, "mounted gen %llu, %d of %d members, %s", (unsigned long long)fs->gen, io_live_devs(fs),
         fs->ndevs, fs->ro ? "read-only" : "read-write");
    *out = fs;
    return 0;
}

// ---- commit -----------------------------------------------------------------------

int check_rw(denfs *fs) {
    if (fs->failed) return -EIO;
    if (fs->ro) return -EROFS;
    return 0;
}

typedef struct dlist {
    dnode **v;
    size_t n, cap;
} dlist;

// Post-order: children first, so each parent gets its children's checksums.
static int seal(denfs *fs, dnode *n, dlist *out) {
    if (n_level(n) > 0) {
        for (int i = 0; i < n_nitems(n); i++) {
            dnode *c = cache_lookup(fs, ie_addr(n, i));
            if (!c || !c->dirty) continue;
            int r = seal(fs, c, out);
            if (r) return r;
            st64(ie_ptr(n, i) + KEY_SIZE + 8, c->csum);
        }
    }
    n->csum = denfs_xxh64(n->buf, fs->bs, 0);
    if (out->n == out->cap) return -ENOMEM;
    out->v[out->n++] = n;
    return 0;
}

static int cmp_addr(const void *a, const void *b) {
    uint64_t x = (*(dnode *const *)a)->addr, y = (*(dnode *const *)b)->addr;
    return x < y ? -1 : x > y;
}

int commit(denfs *fs) {
    if (fs->failed) return -EIO;
    if (fs->ro) return 0;
    int r = wc_flush_all(fs);
    if (r) return r;
    if (fs->ndirty == 0 && !fs->sb_dirty) return 0;

    dlist l = {.cap = fs->ndirty};
    l.v = d_malloc((l.cap ? l.cap : 1) * sizeof(dnode *));
    if (!l.v) return -ENOMEM;
    dnode *root = cache_lookup(fs, fs->root_addr);
    if (root && root->dirty) {
        if ((r = seal(fs, root, &l))) {
            free(l.v);
            return r;
        }
        fs->root_csum = root->csum;
    }
    if (l.n != fs->ndirty) dlog(fs, DENFS_LOG_ERR, "commit: %zu dirty nodes, %zu reachable", fs->ndirty, l.n);

    // Write in address order, coalescing runs into one I/O.
    qsort(l.v, l.n, sizeof(dnode *), cmp_addr);
    size_t per = DENFS_CHUNK_SIZE / fs->bs;
    for (size_t i = 0; i < l.n && r == 0;) {
        size_t j = i + 1;
        while (j < l.n && j - i < per && l.v[j]->addr == l.v[j - 1]->addr + 1) j++;
        for (size_t k = i; k < j; k++) memcpy(fs->scratch + (k - i) * fs->bs, l.v[k]->buf, fs->bs);
        r = io_write(fs, l.v[i]->addr, fs->scratch, j - i);
        i = j;
    }
    if (r == 0) r = io_flush(fs);
    if (r == 0) {
        superblock sb;
        fill_sb(fs, &sb);
        memset(fs->scratch, 0, fs->bs);
        sb_encode(fs->scratch, &sb);
        r = io_write(fs, 1 + fs->txn % SB_SLOTS, fs->scratch, 1);
    }
    if (r == 0) r = io_flush(fs);
    if (r) {
        free(l.v);
        dlog(fs, DENFS_LOG_ERR, "commit of gen %llu failed (%d)", (unsigned long long)fs->txn, r);
        return r;
    }
    for (size_t i = 0; i < l.n; i++) cache_mark_clean(fs, l.v[i]);
    free(l.v);
    alloc_release_pending(fs);
    fs->gen = fs->txn++;
    fs->sb_dirty = false;
    fs->last_commit = now_s(fs, NULL);
    for (int s = 0; s < fs->ndevs; s++)
        if (fs->devs[s].present) fs->devs[s].dev_gen = fs->gen;
    cache_trim(fs);
    return 0;
}

int maybe_commit_dirty(denfs *fs) {
    if (fs->ndirty >= fs->opts.max_dirty_nodes) return commit(fs);
    // Freed blocks only come back at commit. When space runs low, commit
    // early so that e.g. overwriting a large file can reuse its old blocks.
    uint64_t low = 2 * fs->reserve + (uint64_t)fs->nwc * (DENFS_CHUNK_SIZE / fs->bs);
    if (fs->pending_blocks && fs->free_blocks < low) return commit(fs);
    return 0;
}

int denfs_sync(denfs *fs) { return commit(fs); }

int denfs_maybe_commit(denfs *fs, int max_age_s) {
    if (fs->ro || fs->failed) return 0;
    bool dirty = fs->ndirty || fs->sb_dirty;
    for (size_t i = 0; !dirty && i < fs->nwc; i++) dirty = fs->wc[i].used && fs->wc[i].dirty;
    if (!dirty) return 0;
    if (now_s(fs, NULL) - fs->last_commit < max_age_s) return 0;
    return commit(fs);
}

int denfs_unmount(denfs *fs) {
    int r = 0;
    if (!fs->ro && !fs->failed) r = commit(fs);
    fs_free(fs);
    return r;
}

// ---- status --------------------------------------------------------------------------

void denfs_get_status(denfs *fs, denfs_status *st) {
    memset(st, 0, sizeof(*st));
    memcpy(st->fs_uuid, fs->fs_uuid, 16);
    memcpy(st->label, fs->label, 32);
    st->gen = fs->gen;
    st->block_size = fs->bs;
    st->total_blocks = fs->total_blocks;
    st->free_blocks = fs->free_blocks;
    st->next_ino = fs->next_ino;
    st->readonly = fs->ro;
    st->failed = fs->failed;
    st->ndevs = fs->ndevs;
    for (int i = 0; i < fs->ndevs; i++) {
        fsdev *d = &fs->devs[i];
        denfs_dev_status *o = &st->devs[i];
        o->state = d->state;
        o->present = d->present;
        o->diverged = d->diverged;
        memcpy(o->name, d->dev.name, sizeof(o->name));
        memcpy(o->uuid, d->uuid, 16);
        o->since_gen = d->since_gen;
        o->read_errors = d->read_errors;
        o->write_errors = d->write_errors;
        o->csum_errors = d->csum_errors;
        o->repaired = d->repaired;
        if (d->state != DENFS_DEV_EMPTY && (d->state != DENFS_DEV_ACTIVE || !d->present)) st->degraded = true;
    }
    st->unrecoverable = fs->unrecoverable;
    st->scrub_running = fs->scrub_running;
    st->scrub_started = fs->scrub_started;
    st->scrub_finished = fs->scrub_finished;
    st->scrub_items = fs->scrub_items;
    st->scrub_bytes = fs->scrub_bytes;
    st->scrub_repaired = fs->scrub_repaired;
    st->scrub_unrecoverable = fs->scrub_unrecoverable;
    st->last_scrub_repaired = fs->last_scrub_repaired;
    st->last_scrub_unrecoverable = fs->last_scrub_unrecoverable;
}

int denfs_statfs(denfs *fs, denfs_fsinfo *st) {
    st->block_size = fs->bs;
    st->total_blocks = fs->total_blocks - FIRST_DATA_BLOCK;
    st->free_blocks = fs->free_blocks;
    st->avail_blocks = fs->free_blocks > fs->reserve ? fs->free_blocks - fs->reserve : 0;
    return 0;
}

// ---- members -------------------------------------------------------------------------

int denfs_attach(denfs *fs, denfs_dev *dev) {
    int r = check_rw(fs);
    if (r) return r;
    uint8_t *buf = d_malloc(fs->bs > 4096 ? fs->bs : 4096);
    if (!buf) return -ENOMEM;
    devhdr h;
    superblock sb;
    if ((r = dev->ops->read(dev->ctx, 0, buf, 4096)) < 0 || (r = devhdr_decode(buf, &h)) < 0) goto out;
    r = -EINVAL;
    if (memcmp(h.fs_uuid, fs->fs_uuid, 16) != 0 || h.bs != fs->bs || dev->size / fs->bs < fs->total_blocks) goto out;
    int slot = -1;
    for (int s = 0; s < fs->ndevs; s++)
        if (fs->devs[s].state != DENFS_DEV_EMPTY && memcmp(fs->devs[s].uuid, h.dev_uuid, 16) == 0) slot = s;
    if (slot < 0) goto out;
    fsdev *d = &fs->devs[slot];
    r = -EBUSY;
    if (d->present) goto out;
    uint64_t dev_gen = 0;
    if (read_best_sb(dev, fs->bs, fs->fs_uuid, buf, &sb) == 0) dev_gen = sb.gen;
    if (d->state == DENFS_DEV_MISSING && dev_gen > d->since_gen) {
        dlog(fs, DENFS_LOG_ERR, "%s was written after it left the mirror; not attaching it", dev->name);
        d->diverged = true;
        r = -ESTALE;
        goto out;
    }
    d->dev = *dev;
    d->present = true;
    fs->devgen++;
    d->diverged = false;
    d->dev_gen = dev_gen;
    d->state = DENFS_DEV_RESILVER;
    fs->sb_dirty = true;
    dlog(fs, DENFS_LOG_INFO, "member %d (%s) is back; resilvering", slot, dev->name);
    r = commit(fs);
    if (r == 0) r = denfs_scrub_start(fs);
out:
    free(buf);
    return r;
}

int denfs_replace(denfs *fs, int slot, denfs_dev *dev) {
    int r = check_rw(fs);
    if (r) return r;
    if (slot < 0 || slot >= DENFS_MAX_DEVS || slot > fs->ndevs) return -EINVAL;
    if (slot < fs->ndevs && fs->devs[slot].present) return -EBUSY;
    if (dev->size / fs->bs < fs->total_blocks) return -ENOSPC;
    if (!fs->env.random) return -EINVAL;
    devhdr h = {.bs = fs->bs, .total_blocks = fs->total_blocks, .created = now_s(fs, NULL)};
    memcpy(h.fs_uuid, fs->fs_uuid, 16);
    memcpy(h.label, fs->label, 32);
    fs->env.random(fs->env.ctx, h.dev_uuid, 16);
    uint8_t *blk = d_malloc(fs->bs);
    if (!blk) return -ENOMEM;
    r = write_member_header(dev, fs->bs, &h, blk);
    free(blk);
    if (r < 0) return r;
    fsdev *d = &fs->devs[slot];
    memset(d, 0, sizeof(*d));
    d->dev = *dev;
    memcpy(d->uuid, h.dev_uuid, 16);
    d->present = true;
    fs->devgen++;
    d->state = DENFS_DEV_RESILVER;
    if (slot == fs->ndevs) fs->ndevs++;
    fs->sb_dirty = true;
    dlog(fs, DENFS_LOG_INFO, "%s is now member %d; resilvering", dev->name, slot);
    // Metadata blocks that are clean in the cache were never written to the
    // new member; the scrub copies them along with everything else.
    r = commit(fs);
    if (r == 0) r = denfs_scrub_start(fs);
    return r;
}

int denfs_detach(denfs *fs, int slot) {
    int r = check_rw(fs);
    if (r) return r;
    if (slot < 0 || slot >= fs->ndevs || !fs->devs[slot].present) return -EINVAL;
    if (io_live_devs(fs) < 2) return -EBUSY;
    fsdev *d = &fs->devs[slot];
    d->present = false;
    fs->devgen++;
    d->state = DENFS_DEV_MISSING;
    d->since_gen = fs->gen;
    fs->sb_dirty = true;
    return commit(fs);
}
