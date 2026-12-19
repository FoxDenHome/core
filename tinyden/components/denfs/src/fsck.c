// Consistency check of the whole tree. Meant for the Linux tool and tests:
// it keeps a record per inode in RAM.
#include "denfs_int.h"

typedef struct fino {
    uint64_t ino, parent, size, maxend;
    uint32_t mode, nlink;
    uint32_t refs, subdirs;
    bool orphan;
} fino;

typedef struct fdent {
    uint64_t dir, ino;
    uint32_t mode;
} fdent;

typedef struct fctx {
    long problems;
    fino *inos;
    size_t ninos, capinos;
    fdent *dents;
    size_t ndents, capdents;
    uint64_t *orphans;
    size_t norphans, caporphans;
    uint64_t *bits;
    uint64_t used;
    uint64_t nodes[MAX_LEVELS], items[MAX_LEVELS], bytes[MAX_LEVELS];
    struct {
        uint64_t ino, end;
    } * chunks;
    size_t nchunks, capchunks;
} fctx;

#define GROW(arr, n, cap)                                                                                              \
    do {                                                                                                               \
        if ((n) == (cap)) {                                                                                            \
            size_t c2 = (cap) ? (cap) * 2 : 64;                                                                        \
            void *p2 = d_realloc((arr), c2 * sizeof(*(arr)));                                                            \
            if (!p2) return -ENOMEM;                                                                                   \
            (arr) = p2;                                                                                                \
            (cap) = c2;                                                                                                \
        }                                                                                                              \
    } while (0)

#define PROBLEM(fs, c, ...)                                                                                            \
    do {                                                                                                               \
        (c)->problems++;                                                                                               \
        dlog((fs), DENFS_LOG_ERR, "fsck: " __VA_ARGS__);                                                               \
    } while (0)

static void mark(denfs *fs, fctx *c, uint64_t a, uint64_t n) {
    for (uint64_t b = a; b < a + n; b++) {
        if (b >= fs->total_blocks || b < FIRST_DATA_BLOCK) {
            PROBLEM(fs, c, "block %llu out of range", (unsigned long long)b);
            continue;
        }
        if ((c->bits[b >> 6] >> (b & 63)) & 1) {
            PROBLEM(fs, c, "block %llu used twice", (unsigned long long)b);
            continue;
        }
        c->bits[b >> 6] |= 1ULL << (b & 63);
        c->used++;
    }
}

static int check_node(denfs *fs, fctx *c, uint64_t addr, uint64_t csum, int level, const dkey *lo, const dkey *hi) {
    dnode *n;
    int r = node_get(fs, addr, csum, level, &n);
    if (r) {
        PROBLEM(fs, c, "can't read node %llu (%d)", (unsigned long long)addr, r);
        return 0;
    }
    mark(fs, c, addr, 1);
    int cnt = n_nitems(n);
    c->nodes[level]++;
    c->items[level] += (uint64_t)cnt;
    c->bytes[level] += level ? NH_SIZE + (uint64_t)cnt * IE_SIZE : fs->bs - (n_data_start(n) - NH_SIZE - (uint64_t)cnt * LI_SIZE);
    dkey prev = {0}, k;
    for (int i = 0; i < cnt; i++) {
        key_load(&k, level ? ie_ptr(n, i) : li_ptr(n, i));
        if (i > 0 && key_cmp(&prev, &k) >= 0) PROBLEM(fs, c, "node %llu: keys out of order at %d", (unsigned long long)addr, i);
        if ((lo && key_cmp(&k, lo) < 0 && !(level && i == 0)) || (hi && key_cmp(&k, hi) >= 0))
            PROBLEM(fs, c, "node %llu: key %d outside parent's range", (unsigned long long)addr, i);
        prev = k;
    }
    if (cnt == 0 && !(addr == fs->root_addr))
        PROBLEM(fs, c, "node %llu is empty", (unsigned long long)addr);
    if (level > 0) {
        for (int i = 0; i < cnt && r == 0; i++) {
            dkey klo, khi;
            key_load(&klo, ie_ptr(n, i));
            if (i + 1 < cnt) key_load(&khi, ie_ptr(n, i + 1));
            r = check_node(fs, c, ie_addr(n, i), ie_csum(n, i), level - 1, i == 0 ? lo : &klo,
                           i + 1 < cnt ? &khi : hi);
        }
        node_put(fs, n);
        return r;
    }
    uint32_t ds = n_data_start(n);
    if (ds < NH_SIZE + (uint32_t)cnt * LI_SIZE || ds > fs->bs) PROBLEM(fs, c, "leaf %llu: bad data start", (unsigned long long)addr);
    for (int i = 0; i < cnt && r == 0; i++) {
        li_key(n, i, &k);
        uint32_t len;
        uint8_t *d = li_data(n, i, &len);
        if (len && (d < n->buf + ds || d + len > n->buf + fs->bs)) {
            PROBLEM(fs, c, "leaf %llu: item %d data out of bounds", (unsigned long long)addr, i);
            continue;
        }
        switch (k.type) {
        case T_INODE: {
            if (len != DINODE_SIZE) {
                PROBLEM(fs, c, "inode %llu: bad size", (unsigned long long)k.obj);
                break;
            }
            dinode in;
            inode_decode(d, &in);
            GROW(c->inos, c->ninos, c->capinos);
            c->inos[c->ninos++] =
                (fino){.ino = k.obj, .parent = in.parent, .size = in.size, .mode = in.mode, .nlink = in.nlink};
            break;
        }
        case T_DIRENT: {
            const uint8_t *p = d, *end = d + len;
            while (end - p >= 14) {
                uint16_t nl = ld16(p + 12);
                if (end - p < 14 + nl || nl == 0) break;
                GROW(c->dents, c->ndents, c->capdents);
                c->dents[c->ndents++] = (fdent){.dir = k.obj, .ino = ld64(p), .mode = ld32(p + 8)};
                p += 14 + nl;
            }
            if (p != end) PROBLEM(fs, c, "dir %llu: malformed entries", (unsigned long long)k.obj);
            break;
        }
        case T_CHUNK: {
            dchunk ch;
            chunk_decode(d, len, &ch);
            if (ch.len == 0 || ch.len > DENFS_CHUNK_SIZE) PROBLEM(fs, c, "inode %llu chunk %llu: bad length", (unsigned long long)k.obj, (unsigned long long)k.off);
            if (!(ch.flags & CHUNK_INLINE)) {
                uint64_t nb = 0;
                for (int f = 0; f < ch.nfrag; f++) {
                    mark(fs, c, ch.frag[f].addr, ch.frag[f].nblocks);
                    nb += ch.frag[f].nblocks;
                }
                if (nb != (ch.len + fs->bs - 1) / fs->bs) PROBLEM(fs, c, "inode %llu chunk %llu: wrong block count", (unsigned long long)k.obj, (unsigned long long)k.off);
            } else if (denfs_xxh64(ch.inline_data, ch.len, 0) != ch.csum) {
                PROBLEM(fs, c, "inode %llu chunk %llu: inline checksum", (unsigned long long)k.obj, (unsigned long long)k.off);
            }
            GROW(c->chunks, c->nchunks, c->capchunks);
            c->chunks[c->nchunks].ino = k.obj;
            c->chunks[c->nchunks].end = k.off * DENFS_CHUNK_SIZE + ch.len;
            c->nchunks++;
            break;
        }
        case T_SYMLINK:
            break;
        case T_ORPHAN:
            GROW(c->orphans, c->norphans, c->caporphans);
            c->orphans[c->norphans++] = k.off;
            break;
        default:
            PROBLEM(fs, c, "unknown item type %d", k.type);
        }
    }
    node_put(fs, n);
    return r;
}

static fino *find_ino(fctx *c, uint64_t ino) {
    size_t lo = 0, hi = c->ninos;
    while (lo < hi) {
        size_t m = (lo + hi) / 2;
        if (c->inos[m].ino < ino)
            lo = m + 1;
        else
            hi = m;
    }
    return lo < c->ninos && c->inos[lo].ino == ino ? &c->inos[lo] : NULL;
}

long denfs_fsck(denfs *fs) {
    fctx c = {0};
    size_t words = (size_t)((fs->total_blocks + 63) / 64);
    c.bits = d_calloc(words, sizeof(uint64_t));
    if (!c.bits) return -ENOMEM;
    int r = check_node(fs, &c, fs->root_addr, fs->root_csum, fs->root_level, NULL, NULL);
    if (r < 0) goto out;
    // inos come out of the walk in key order, so they are sorted
    for (size_t i = 0; i < c.norphans; i++) {
        fino *f = find_ino(&c, c.orphans[i]);
        if (f) f->orphan = true;
    }
    for (size_t i = 0; i < c.ndents; i++) {
        fdent *d = &c.dents[i];
        fino *dir = find_ino(&c, d->dir), *t = find_ino(&c, d->ino);
        if (!dir || !S_ISDIR(dir->mode)) PROBLEM(fs, &c, "entry in %llu, which is not a directory", (unsigned long long)d->dir);
        if (!t) {
            PROBLEM(fs, &c, "dir %llu: entry for missing inode %llu", (unsigned long long)d->dir, (unsigned long long)d->ino);
            continue;
        }
        t->refs++;
        if ((t->mode & S_IFMT) != (d->mode & S_IFMT)) PROBLEM(fs, &c, "inode %llu: type differs from its entry", (unsigned long long)d->ino);
        if (t->parent != d->dir) PROBLEM(fs, &c, "inode %llu: parent %llu, but listed in %llu", (unsigned long long)d->ino, (unsigned long long)t->parent, (unsigned long long)d->dir);
        if (S_ISDIR(t->mode) && dir) dir->subdirs++;
    }
    for (size_t i = 0; i < c.nchunks; i++) {
        fino *f = find_ino(&c, c.chunks[i].ino);
        if (!f) {
            PROBLEM(fs, &c, "chunk of missing inode %llu", (unsigned long long)c.chunks[i].ino);
            continue;
        }
        if (c.chunks[i].end > f->maxend) f->maxend = c.chunks[i].end;
    }
    for (size_t i = 0; i < c.ninos; i++) {
        fino *f = &c.inos[i];
        if (f->ino == DENFS_ROOT_INO) {
            if (f->refs) PROBLEM(fs, &c, "root is listed in a directory");
        } else if (f->refs != 1 && !(f->refs == 0 && f->orphan)) {
            PROBLEM(fs, &c, "inode %llu has %u entries", (unsigned long long)f->ino, f->refs);
        }
        if (S_ISDIR(f->mode) && f->nlink != 2 + f->subdirs)
            PROBLEM(fs, &c, "dir %llu: nlink %u, expected %u", (unsigned long long)f->ino, f->nlink, 2 + f->subdirs);
        if (f->maxend > f->size)
            PROBLEM(fs, &c, "inode %llu: data past its size (%llu > %llu)", (unsigned long long)f->ino, (unsigned long long)f->maxend, (unsigned long long)f->size);
        if (f->ino >= fs->next_ino) PROBLEM(fs, &c, "inode %llu >= next_ino", (unsigned long long)f->ino);
    }
    for (int l = fs->root_level; l >= 0; l--)
        dlog(fs, DENFS_LOG_INFO, "level %d: %llu nodes, %llu items, %.0f%% full", l, (unsigned long long)c.nodes[l],
             (unsigned long long)c.items[l], c.nodes[l] ? 100.0 * (double)c.bytes[l] / ((double)c.nodes[l] * fs->bs) : 0.0);
    dlog(fs, DENFS_LOG_INFO, "%zu inodes, %zu directory entries, %zu chunks", c.ninos, c.ndents, c.nchunks);
    if (!find_ino(&c, DENFS_ROOT_INO)) PROBLEM(fs, &c, "no root directory");
    // Block accounting (exact after a commit, when nothing is pending)
    uint64_t pending = 0;
    for (size_t i = 0; i < fs->npending; i++) pending += fs->pending[i].nblocks;
    uint64_t in_use = fs->total_blocks - FIRST_DATA_BLOCK - fs->free_blocks - pending;
    if (in_use != c.used)
        PROBLEM(fs, &c, "allocator has %llu blocks in use, tree references %llu", (unsigned long long)in_use, (unsigned long long)c.used);
out:
    free(c.bits);
    free(c.inos);
    free(c.dents);
    free(c.orphans);
    free(c.chunks);
    return r < 0 ? r : c.problems;
}
