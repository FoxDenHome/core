// Metadata block cache. Dirty nodes (copied-on-write in this transaction) stay
// in memory until commit; clean ones are evicted LRU when unreferenced.
#include "denfs_int.h"

static size_t hslot(denfs *fs, uint64_t addr) { return (size_t)((addr * 0x9E3779B97F4A7C15ULL) >> 20) & (fs->hsize - 1); }

int cache_init(denfs *fs) {
    size_t want = fs->opts.cache_nodes + fs->opts.max_dirty_nodes;
    fs->hsize = 64;
    while (fs->hsize < want) fs->hsize <<= 1;
    fs->htab = d_calloc(fs->hsize, sizeof(dnode *));
    if (!fs->htab) return -ENOMEM;
    fs->lru.lprev = fs->lru.lnext = &fs->lru;
    return 0;
}

static void lru_remove(denfs *fs, dnode *n) {
    if (!n->lnext) return;
    n->lprev->lnext = n->lnext;
    n->lnext->lprev = n->lprev;
    n->lprev = n->lnext = NULL;
    fs->nclean_lru--;
}

static void lru_push(denfs *fs, dnode *n) {
    n->lnext = fs->lru.lnext;
    n->lprev = &fs->lru;
    fs->lru.lnext->lprev = n;
    fs->lru.lnext = n;
    fs->nclean_lru++;
}

static void hash_insert(denfs *fs, dnode *n) {
    size_t h = hslot(fs, n->addr);
    n->hnext = fs->htab[h];
    fs->htab[h] = n;
}

static void hash_remove(denfs *fs, dnode *n) {
    dnode **pp = &fs->htab[hslot(fs, n->addr)];
    while (*pp && *pp != n) pp = &(*pp)->hnext;
    if (*pp) *pp = n->hnext;
    n->hnext = NULL;
}

dnode *cache_lookup(denfs *fs, uint64_t addr) {
    for (dnode *n = fs->htab[hslot(fs, addr)]; n; n = n->hnext)
        if (n->addr == addr) return n;
    return NULL;
}

static void node_destroy(denfs *fs, dnode *n) {
    free(n->buf);
    free(n);
    fs->nnodes--;
}

void cache_trim(denfs *fs) {
    while (fs->nclean_lru > fs->opts.cache_nodes) {
        dnode *n = fs->lru.lprev;
        lru_remove(fs, n);
        hash_remove(fs, n);
        node_destroy(fs, n);
    }
}

void cache_destroy(denfs *fs) {
    if (!fs->htab) return;
    for (size_t i = 0; i < fs->hsize; i++) {
        dnode *n = fs->htab[i];
        while (n) {
            dnode *next = n->hnext;
            node_destroy(fs, n);
            n = next;
        }
    }
    free(fs->htab);
    fs->htab = NULL;
}

static dnode *node_alloc(denfs *fs) {
    dnode *n = d_calloc(1, sizeof(*n));
    if (!n) return NULL;
    n->buf = d_malloc(fs->bs);
    if (!n->buf) {
        free(n);
        return NULL;
    }
    fs->nnodes++;
    return n;
}

int node_get(denfs *fs, uint64_t addr, uint64_t csum, int level, dnode **out) {
    dnode *n = cache_lookup(fs, addr);
    if (n) {
        if (n->refs++ == 0) lru_remove(fs, n);
        *out = n;
        return 0;
    }
    if (addr < FIRST_DATA_BLOCK || addr >= fs->total_blocks) {
        dlog(fs, DENFS_LOG_ERR, "metadata pointer to block %llu is out of range", (unsigned long long)addr);
        return -EIO;
    }
    n = node_alloc(fs);
    if (!n) return -ENOMEM;
    dfrag f = {addr, 1};
    int r = io_read_verified(fs, &f, 1, fs->bs, csum, n->buf);
    if (r == 0) {
        if (ld32(n->buf) != NODE_MAGIC || ld64(n->buf + 16) != addr || n_level(n) != level ||
            n_nitems(n) > (level ? max_internal(fs) : (int)((fs->bs - NH_SIZE) / LI_SIZE))) {
            // The checksum matched, so this is a bug or a stale pointer, not rot.
            dlog(fs, DENFS_LOG_ERR, "metadata block %llu has a bad header", (unsigned long long)addr);
            r = -EIO;
        }
    }
    if (r < 0) {
        node_destroy(fs, n);
        return r;
    }
    n->addr = addr;
    n->csum = csum;
    n->refs = 1;
    hash_insert(fs, n);
    *out = n;
    return 0;
}

void node_put(denfs *fs, dnode *n) {
    if (!n) return;
    if (--n->refs > 0) return;
    if (n->freed) {
        node_destroy(fs, n);
        return;
    }
    if (!n->dirty) {
        lru_push(fs, n);
        cache_trim(fs);
    }
}

static void init_header(denfs *fs, dnode *n, int level) {
    memset(n->buf, 0, fs->bs);
    st32(n->buf, NODE_MAGIC);
    n->buf[4] = (uint8_t)level;
    st64(n->buf + 8, fs->txn);
    st64(n->buf + 16, n->addr);
    st32(n->buf + 24, fs->bs);
}

int node_new(denfs *fs, int level, dnode **out) {
    uint64_t addr;
    int r = alloc_meta(fs, &addr);
    if (r < 0) return r;
    dnode *n = node_alloc(fs);
    if (!n) {
        alloc_free(fs, addr, 1, fs->txn);
        return -ENOMEM;
    }
    n->addr = addr;
    n->dirty = true;
    n->refs = 1;
    init_header(fs, n, level);
    hash_insert(fs, n);
    fs->ndirty++;
    *out = n;
    return 0;
}

// Give a clean node a new address so it can be modified; the old block is
// freed once the next commit lands. No-op if already dirty.
int node_cow(denfs *fs, dnode *n) {
    if (n->dirty) return 0;
    uint64_t addr;
    int r = alloc_meta(fs, &addr);
    if (r < 0) return r;
    alloc_free(fs, n->addr, 1, n_gen(n));
    hash_remove(fs, n);
    n->addr = addr;
    n->dirty = true;
    st64(n->buf + 8, fs->txn);
    st64(n->buf + 16, addr);
    hash_insert(fs, n);
    fs->ndirty++;
    return 0;
}

// Drop a node from the tree. Its memory goes when the last reference does.
void node_free(denfs *fs, dnode *n) {
    alloc_free(fs, n->addr, 1, n->dirty ? fs->txn : n_gen(n));
    if (n->dirty) fs->ndirty--;
    n->dirty = false;
    lru_remove(fs, n);
    hash_remove(fs, n);
    n->freed = true;
}

void cache_mark_clean(denfs *fs, dnode *n) {
    if (!n->dirty) return;
    n->dirty = false;
    fs->ndirty--;
    if (n->refs == 0) lru_push(fs, n);
}
