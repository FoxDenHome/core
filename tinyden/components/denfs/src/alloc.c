// Block allocator: one bit per block, rebuilt at mount by walking the tree,
// so there is no free-space map on disk to get out of step.
//
// Blocks that the committed tree still references are not reused until the
// next commit has landed (they go on the pending list); blocks allocated and
// freed within the same transaction are reusable at once.
#include "denfs_int.h"

#define BIT_TEST(bm, i) (((bm)[(i) >> 6] >> ((i) & 63)) & 1)
#define BIT_SET(bm, i) ((bm)[(i) >> 6] |= (1ULL << ((i) & 63)))
#define BIT_CLR(bm, i) ((bm)[(i) >> 6] &= ~(1ULL << ((i) & 63)))

int alloc_init(denfs *fs) {
    size_t words = (size_t)((fs->total_blocks + 63) / 64);
    fs->bitmap = d_calloc(words, sizeof(uint64_t));
    if (!fs->bitmap) return -ENOMEM;
    // Reserved area and the bits past the end
    for (uint64_t i = 0; i < FIRST_DATA_BLOCK; i++) BIT_SET(fs->bitmap, i);
    for (uint64_t i = fs->total_blocks; i < (uint64_t)words * 64; i++) BIT_SET(fs->bitmap, i);
    fs->free_blocks = fs->total_blocks - FIRST_DATA_BLOCK;
    // Keep some room so deletes (which need new metadata blocks) still work on a full disk
    fs->reserve = fs->total_blocks / 200;
    if (fs->reserve < 64) fs->reserve = 64;
    fs->meta_cursor = FIRST_DATA_BLOCK;
    fs->data_cursor = FIRST_DATA_BLOCK + (fs->total_blocks - FIRST_DATA_BLOCK) / 32;
    return 0;
}

bool alloc_test(denfs *fs, uint64_t addr) { return addr < fs->total_blocks && BIT_TEST(fs->bitmap, addr); }

void alloc_mark(denfs *fs, uint64_t addr, uint64_t n) {
    for (uint64_t i = addr; i < addr + n; i++) {
        if (!BIT_TEST(fs->bitmap, i)) {
            BIT_SET(fs->bitmap, i);
            fs->free_blocks--;
        }
    }
}

static void clear_range(denfs *fs, uint64_t addr, uint64_t n) {
    for (uint64_t i = addr; i < addr + n; i++) {
        if (BIT_TEST(fs->bitmap, i)) {
            BIT_CLR(fs->bitmap, i);
            fs->free_blocks++;
        } else {
            dlog(fs, DENFS_LOG_ERR, "freeing free block %llu", (unsigned long long)i);
        }
    }
}

// Find the first free block at or after `from` (wrapping once). Returns
// total_blocks if none.
static uint64_t find_free(denfs *fs, uint64_t from) {
    size_t words = (size_t)((fs->total_blocks + 63) / 64);
    if (from >= fs->total_blocks) from = FIRST_DATA_BLOCK;
    size_t w = (size_t)(from >> 6);
    uint64_t first = fs->bitmap[w] | ((1ULL << (from & 63)) - 1);
    for (size_t k = 0; k <= words; k++) {
        uint64_t v = k == 0 ? first : fs->bitmap[w];
        if (v != ~0ULL) return ((uint64_t)w << 6) + (uint64_t)__builtin_ctzll(~v);
        if (++w == words) w = 0;
    }
    return fs->total_blocks;
}

// Length of the free run starting at `a`, capped at `max`.
static uint64_t run_len(denfs *fs, uint64_t a, uint64_t max) {
    uint64_t n = 0;
    while (n < max && a + n < fs->total_blocks && !BIT_TEST(fs->bitmap, a + n)) n++;
    return n;
}

int alloc_meta(denfs *fs, uint64_t *addr) {
    if (fs->free_blocks == 0) return -ENOSPC;
    uint64_t a = find_free(fs, fs->meta_cursor);
    if (a >= fs->total_blocks) return -ENOSPC;
    alloc_mark(fs, a, 1);
    fs->meta_cursor = a + 1;
    *addr = a;
    return 0;
}

int alloc_data(denfs *fs, uint32_t nblocks, dfrag *frags, int *nfrag) {
    if (fs->free_blocks < (uint64_t)nblocks + fs->reserve) return -ENOSPC;
    // First look for one contiguous run, scanning the whole disk at most once.
    uint64_t a = fs->data_cursor, covered = 0;
    uint64_t span = fs->total_blocks - FIRST_DATA_BLOCK;
    while (covered < span) {
        uint64_t f = find_free(fs, a);
        if (f >= fs->total_blocks) break;
        covered += f >= a ? f - a : (fs->total_blocks - a) + (f - FIRST_DATA_BLOCK);
        uint64_t r = run_len(fs, f, nblocks);
        if (r == nblocks) {
            alloc_mark(fs, f, nblocks);
            frags[0].addr = f;
            frags[0].nblocks = nblocks;
            *nfrag = 1;
            fs->data_cursor = f + nblocks;
            return 0;
        }
        covered += r + 1;
        a = f + r + 1;
        if (a >= fs->total_blocks) a = FIRST_DATA_BLOCK;
    }
    // Fragmented: take up to MAX_FRAGS of the largest-found runs greedily.
    int nf = 0;
    uint32_t need = nblocks;
    a = fs->data_cursor;
    for (uint64_t tries = 0; need && tries < fs->total_blocks; tries++) {
        a = find_free(fs, a);
        if (a >= fs->total_blocks) break;
        uint64_t r = run_len(fs, a, need);
        if (nf == MAX_FRAGS - 1 && r < need) {
            a += r + 1;
            continue;
        }
        frags[nf].addr = a;
        frags[nf].nblocks = (uint32_t)r;
        alloc_mark(fs, a, r);
        need -= (uint32_t)r;
        nf++;
        a += r;
    }
    if (need) {
        for (int i = 0; i < nf; i++) clear_range(fs, frags[i].addr, frags[i].nblocks);
        return -ENOSPC;
    }
    *nfrag = nf;
    fs->data_cursor = a;
    return 0;
}

void alloc_free(denfs *fs, uint64_t addr, uint64_t n, uint64_t birth_gen) {
    if (birth_gen >= fs->txn) {
        clear_range(fs, addr, n);
        return;
    }
    if (fs->npending == fs->cap_pending) {
        size_t cap = fs->cap_pending ? fs->cap_pending * 2 : 256;
        dfrag *p = d_realloc(fs->pending, cap * sizeof(*p));
        if (!p) {
            // Leak the blocks until the next mount rather than risk reusing them early
            dlog(fs, DENFS_LOG_WARN, "out of memory; leaking %llu blocks until remount", (unsigned long long)n);
            return;
        }
        fs->pending = p;
        fs->cap_pending = cap;
    }
    fs->pending[fs->npending].addr = addr;
    fs->pending[fs->npending].nblocks = (uint32_t)n;
    fs->npending++;
    fs->pending_blocks += n;
}

void alloc_release_pending(denfs *fs) {
    for (size_t i = 0; i < fs->npending; i++) clear_range(fs, fs->pending[i].addr, fs->pending[i].nblocks);
    fs->npending = 0;
    fs->pending_blocks = 0;
}
