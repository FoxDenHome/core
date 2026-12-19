// denfs internals. See docs/denfs.md for the on-disk format.
#pragma once

#include "denfs.h"

#include <errno.h>
#ifndef EUCLEAN // not in newlib
#define EUCLEAN 117
#endif
#include <stdarg.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>

#ifdef ESP_PLATFORM
#include "esp_heap_caps.h"
// On the ESP32-P4, denfs keeps everything (node cache, bitmap, chunk caches)
// in PSRAM: allocations of 16 KiB and under would otherwise come from internal
// RAM, and a full node cache would leave none for TLS, DMA and task stacks.
#define DENFS_CAPS_PREFERRED (MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT)
#define d_malloc(n) heap_caps_malloc_prefer((n), 2, DENFS_CAPS_PREFERRED, MALLOC_CAP_8BIT)
#define d_calloc(n, m) heap_caps_calloc_prefer((n), (m), 2, DENFS_CAPS_PREFERRED, MALLOC_CAP_8BIT)
#define d_realloc(p, n) heap_caps_realloc_prefer((p), (n), 2, DENFS_CAPS_PREFERRED, MALLOC_CAP_8BIT)
#else
#define d_malloc malloc
#define d_calloc calloc
#define d_realloc realloc
#endif

// ---- On-disk constants ------------------------------------------------------

#define DEV_MAGIC "DENFSDEV"
#define SB_MAGIC "DENFSSB1"
#define NODE_MAGIC 0x444f4e44u // "DNOD"
#define DENFS_VERSION 1

#define SB_SLOTS 8
#define FIRST_DATA_BLOCK (1 + SB_SLOTS) // block 0: member header, 1..8: superblock ring
#define HDR_BYTES 512                   // header and superblock live in the first 512 bytes of their block

#define MAX_FRAGS 4
#define MAX_LEVELS 8
#define FIRST_INO 16

// Item types (key.type). Keys sort by (obj, type, off).
enum {
    T_INODE = 1,   // (ino, 1, 0): struct dinode
    T_DIRENT = 2,  // (dir, 2, hash<<8): one or more entries whose names hash alike
    T_CHUNK = 3,   // (ino, 3, chunk index): 64 KiB of file data, inline or in blocks
    T_SYMLINK = 4, // (ino, 4, 0): link target
    T_ORPHAN = 5,  // (0, 5, ino): unlinked while open; deleted at the next mount
};

// Node layout
#define NH_SIZE 32 // header: magic u32, level u8, pad u8, nitems u16, gen u64, addr u64, data_start u32, pad u32
#define KEY_SIZE 17
#define LI_SIZE (KEY_SIZE + 4) // leaf item: key, data offset u16, data length u16
#define IE_SIZE (KEY_SIZE + 24) // internal entry: key, addr u64, csum u64, gen u64

// Chunk item: gen u64, len u32, csum u64, nfrag u8, flags u8, then frags or inline data
#define CHUNK_HDR 22
#define FRAG_SIZE 10 // addr u64, nblocks u16
#define CHUNK_INLINE 1
#define INLINE_MAX 512

#define DINODE_SIZE 84

// ---- Little-endian helpers --------------------------------------------------

static inline uint16_t ld16(const uint8_t *p) { return (uint16_t)(p[0] | (p[1] << 8)); }
static inline uint32_t ld32(const uint8_t *p) {
    return (uint32_t)p[0] | ((uint32_t)p[1] << 8) | ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}
static inline uint64_t ld64(const uint8_t *p) { return (uint64_t)ld32(p) | ((uint64_t)ld32(p + 4) << 32); }
static inline void st16(uint8_t *p, uint16_t v) {
    p[0] = (uint8_t)v;
    p[1] = (uint8_t)(v >> 8);
}
static inline void st32(uint8_t *p, uint32_t v) {
    for (int i = 0; i < 4; i++) p[i] = (uint8_t)(v >> (8 * i));
}
static inline void st64(uint8_t *p, uint64_t v) {
    st32(p, (uint32_t)v);
    st32(p + 4, (uint32_t)(v >> 32));
}

// ---- Keys --------------------------------------------------------------------

typedef struct dkey {
    uint64_t obj;
    uint8_t type;
    uint64_t off;
} dkey;

static inline void key_load(dkey *k, const uint8_t *p) {
    k->obj = ld64(p);
    k->type = p[8];
    k->off = ld64(p + 9);
}
static inline void key_store(uint8_t *p, const dkey *k) {
    st64(p, k->obj);
    p[8] = k->type;
    st64(p + 9, k->off);
}
static inline int key_cmp(const dkey *a, const dkey *b) {
    if (a->obj != b->obj) return a->obj < b->obj ? -1 : 1;
    if (a->type != b->type) return a->type < b->type ? -1 : 1;
    if (a->off != b->off) return a->off < b->off ? -1 : 1;
    return 0;
}
static inline dkey mkkey(uint64_t obj, uint8_t type, uint64_t off) {
    dkey k = {obj, type, off};
    return k;
}

// ---- In-memory structures ---------------------------------------------------

typedef struct dnode {
    uint64_t addr;
    uint64_t csum; // valid when clean
    bool dirty;
    bool freed; // dropped from the tree while still referenced
    int refs;
    struct dnode *hnext;
    struct dnode *lprev, *lnext; // LRU of clean, unreferenced nodes
    uint8_t *buf;
} dnode;

typedef struct dpath {
    dnode *n[MAX_LEVELS];
    int slot[MAX_LEVELS];
    int top; // level of the root; n[0] is the leaf
} dpath;

typedef struct dfrag {
    uint64_t addr;
    uint32_t nblocks;
} dfrag;

typedef struct dchunk {
    uint64_t gen;
    uint32_t len;
    uint64_t csum;
    int nfrag;
    uint8_t flags;
    dfrag frag[MAX_FRAGS];
    const uint8_t *inline_data; // points into the item, valid while the path is held
} dchunk;

typedef struct dinode {
    uint32_t mode, uid, gid, nlink, flags;
    uint64_t size, parent;
    int64_t atime, mtime, ctime, btime;
    uint32_t atime_ns, mtime_ns, ctime_ns, btime_ns;
} dinode;

typedef struct wchunk {
    bool used, dirty;
    bool wb; // being written back (denfs_wb_*): not evicted while that runs
    uint64_t ino, idx;
    uint32_t len;
    uint64_t lru;
    uint8_t *buf; // DENFS_CHUNK_SIZE; what's past len is undefined
} wchunk;

typedef struct rchunk {
    bool used;
    uint64_t ino, idx, gen, addr; // the chunk item it was read for
    uint32_t len;
    uint64_t lru;
    uint8_t *buf; // DENFS_CHUNK_SIZE, verified, zeroed past len
} rchunk;

typedef struct fsdev {
    denfs_dev dev;
    bool present;  // attached and taking writes
    bool diverged; // attached but ignored
    int state;     // DENFS_DEV_* as recorded in the superblock
    uint8_t uuid[16];
    uint64_t since_gen;
    uint64_t dev_gen; // newest superblock found on it at mount
    uint64_t read_errors, write_errors, csum_errors, repaired;
} fsdev;

typedef struct openent {
    uint64_t ino;
    uint32_t count;
} openent;

struct denfs {
    denfs_env env;
    denfs_mount_opts opts;
    uint32_t bs;
    uint64_t total_blocks;
    uint8_t fs_uuid[16];
    char label[32];

    fsdev devs[DENFS_MAX_DEVS];
    int ndevs; // superblock slots in use (highest non-empty + 1)
    int read_rr;

    // Superblock state
    uint64_t gen; // last committed generation
    uint64_t txn; // generation being built = gen + 1
    uint64_t root_addr, root_csum;
    int root_level;
    uint64_t next_ino;
    bool sb_dirty;
    bool ro, failed;
    int64_t last_commit;

    // Allocator
    uint64_t *bitmap;
    uint64_t free_blocks, reserve;
    uint64_t meta_cursor, data_cursor;
    dfrag *pending;
    size_t npending, cap_pending;
    uint64_t pending_blocks; // blocks in `pending`

    // Node cache
    dnode **htab;
    size_t hsize;
    dnode lru; // sentinel
    size_t nclean_lru, ndirty, nnodes;

    // Write-back chunk buffers
    wchunk *wc;
    size_t nwc;
    uint64_t wc_tick; // also the read cache's LRU clock

    // Write-back outside the lock (denfs_wb_*). Between begin and end only
    // denfs_wb_io touches c.csum and failed, and it reads data; the rest is
    // the lock's.
    struct {
        bool active, stale; // stale: the chunk changed, drop the copy
        uint64_t ino, idx;
        wchunk *w;
        uint64_t lru;    // w->lru at begin; changes with every write to it
        uint64_t devgen; // fs->devgen at begin
        uint32_t bs;
        dchunk c; // the reserved blocks; csum filled in by denfs_wb_io
        const uint8_t *data; // what is written: the cached chunk's buffer, or
                             // the original once the chunk changed (wc_unshare)
        uint8_t *spare;      // DENFS_CHUNK_SIZE, for wc_unshare
        int ndevs;
        denfs_dev dev[DENFS_MAX_DEVS];
        bool use[DENFS_MAX_DEVS], failed[DENFS_MAX_DEVS];
    } wb;
    uint64_t devgen; // bumped whenever a member comes or goes

    // Read cache. An entry is keyed by its chunk item's generation and first
    // block: a rewrite gets new blocks (freed ones are only reused after the
    // commit) and a later transaction a new generation, so an entry can't
    // match a chunk it wasn't read from.
    rchunk *rc;
    size_t nrc;

    openent *open;
    size_t nopen, cap_open;

    // Scrub
    bool scrub_running;
    dkey scrub_cursor;
    bool scrub_meta_done;
    uint64_t scrub_seen[MAX_LEVELS]; // last metadata block verified per level
    int64_t scrub_started, scrub_finished;
    uint64_t scrub_items, scrub_bytes, scrub_repaired, scrub_unrecoverable;
    uint64_t last_scrub_repaired, last_scrub_unrecoverable;
    uint64_t unrecoverable;

    uint8_t *scratch;  // DENFS_CHUNK_SIZE
    uint8_t *scratch2; // DENFS_CHUNK_SIZE
    uint8_t *nodetmp;  // one block, for splits
};

// ---- Functions shared between files ------------------------------------------

void dlog(denfs *fs, int level, const char *fmt, ...) __attribute__((format(printf, 3, 4)));
int64_t now_s(denfs *fs, uint32_t *ns);

// io.c
int io_read_verified(denfs *fs, const dfrag *frags, int nfrag, uint32_t len, uint64_t csum, uint8_t *buf);
int io_write(denfs *fs, uint64_t addr, const void *buf, size_t nblocks);
int io_flush(denfs *fs);
int io_scrub_extent(denfs *fs, const dfrag *frags, int nfrag, uint32_t len, uint64_t csum, uint8_t *buf);
void io_fail_dev(denfs *fs, int i, const char *why);
int io_live_devs(denfs *fs);

// alloc.c
int alloc_init(denfs *fs);
void alloc_mark(denfs *fs, uint64_t addr, uint64_t n);
bool alloc_test(denfs *fs, uint64_t addr);
int alloc_meta(denfs *fs, uint64_t *addr);
int alloc_data(denfs *fs, uint32_t nblocks, dfrag *frags, int *nfrag);
void alloc_free(denfs *fs, uint64_t addr, uint64_t n, uint64_t birth_gen);
void alloc_release_pending(denfs *fs);

// node.c
int cache_init(denfs *fs);
void cache_destroy(denfs *fs);
int node_get(denfs *fs, uint64_t addr, uint64_t csum, int level, dnode **out);
void node_put(denfs *fs, dnode *n);
int node_new(denfs *fs, int level, dnode **out);
int node_cow(denfs *fs, dnode *n);
void node_free(denfs *fs, dnode *n);
dnode *cache_lookup(denfs *fs, uint64_t addr);
void cache_mark_clean(denfs *fs, dnode *n);
void cache_trim(denfs *fs);

static inline int n_level(const dnode *n) { return n->buf[4]; }
static inline int n_nitems(const dnode *n) { return ld16(n->buf + 6); }
static inline void n_set_nitems(dnode *n, int v) { st16(n->buf + 6, (uint16_t)v); }
static inline uint64_t n_gen(const dnode *n) { return ld64(n->buf + 8); }
static inline uint32_t n_data_start(const dnode *n) { return ld32(n->buf + 24); }
static inline void n_set_data_start(dnode *n, uint32_t v) { st32(n->buf + 24, v); }
static inline uint8_t *li_ptr(dnode *n, int i) { return n->buf + NH_SIZE + i * LI_SIZE; }
static inline uint8_t *ie_ptr(dnode *n, int i) { return n->buf + NH_SIZE + i * IE_SIZE; }
static inline void li_key(dnode *n, int i, dkey *k) { key_load(k, li_ptr(n, i)); }
static inline uint8_t *li_data(dnode *n, int i, uint32_t *len) {
    uint8_t *p = li_ptr(n, i);
    if (len) *len = ld16(p + KEY_SIZE + 2);
    return n->buf + ld16(p + KEY_SIZE);
}
static inline uint64_t ie_addr(dnode *n, int i) { return ld64(ie_ptr(n, i) + KEY_SIZE); }
static inline uint64_t ie_csum(dnode *n, int i) { return ld64(ie_ptr(n, i) + KEY_SIZE + 8); }
static inline int max_internal(const denfs *fs) { return (int)((fs->bs - NH_SIZE) / IE_SIZE); }
static inline uint32_t max_item(const denfs *fs) { return (fs->bs - NH_SIZE) / 4 - LI_SIZE; }

// btree.c
void path_init(dpath *p);
void path_release(denfs *fs, dpath *p);
int bt_search(denfs *fs, const dkey *k, dpath *p, int ins_len, bool cow);
int bt_seek(denfs *fs, const dkey *k, dpath *p); // first item >= k; 1 at end
int bt_next(denfs *fs, dpath *p);                 // 1 at end
int bt_get(denfs *fs, const dkey *k, void *buf, uint32_t cap, uint32_t *len);
int bt_insert(denfs *fs, const dkey *k, const void *data, uint32_t len);
int bt_put(denfs *fs, const dkey *k, const void *data, uint32_t len); // insert or replace
int bt_delete(denfs *fs, const dkey *k);
int bt_walk(denfs *fs, int (*cb)(denfs *fs, dnode *n, int level, void *ctx), void *ctx);

// super.c
int commit(denfs *fs);
int check_rw(denfs *fs);
int maybe_commit_dirty(denfs *fs);

// inode.c
void chunk_decode(const uint8_t *p, uint32_t len, dchunk *c);
void inode_decode(const uint8_t *p, dinode *in);
int wc_flush_all(denfs *fs);
int fs_process_orphans(denfs *fs);
