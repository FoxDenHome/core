// denfs tests: random operations checked against an in-memory model, with
// remounts, simulated power loss (including in the middle of a commit), bit
// rot on one or both members, degraded operation, resilvering and split brain.
//
//   denfs-test [seed] [iterations]
#include "denfs.h"

#include <assert.h>
#include <errno.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>

static unsigned long long rng_state;
static uint64_t rnd(void) {
    rng_state ^= rng_state << 13;
    rng_state ^= rng_state >> 7;
    rng_state ^= rng_state << 17;
    return rng_state;
}
static uint64_t rndn(uint64_t n) { return n ? rnd() % n : 0; }

#define CHECK(cond, ...)                                                                                               \
    do {                                                                                                               \
        if (!(cond)) {                                                                                                 \
            fprintf(stderr, "%s:%d: CHECK failed: %s: ", __FILE__, __LINE__, #cond);                                 \
            fprintf(stderr, __VA_ARGS__);                                                                              \
            fprintf(stderr, "\n");                                                                                     \
            exit(1);                                                                                                   \
        }                                                                                                              \
    } while (0)
#define OK(expr)                                                                                                       \
    do {                                                                                                               \
        long _r = (long)(expr);                                                                                        \
        CHECK(_r >= 0, "%s returned %ld (%s)", #expr, _r, strerror((int)-_r));                                         \
    } while (0)

// ---- Memory device with power-loss simulation ----------------------------------------

#define SECTOR 512

typedef struct wlog {
    uint64_t off;
    uint32_t len;
    uint8_t *data;
} wlog;

typedef struct memdev {
    uint64_t size;
    uint8_t *cur;  // what reads see
    uint8_t *disk; // what survives power loss
    wlog *log;     // writes since the last flush
    size_t nlog, caplog;
    long writes_left; // < 0: unlimited; 0: further writes are silently lost (power is gone)
    bool fail_writes; // return EIO
    bool detached;    // reads and writes fail
    uint64_t nwrites;
    // A write started with m_write_start, done at m_write_wait
    bool pending;
    uint64_t p_off;
    const void *p_buf;
    size_t p_len;
} memdev;

static int m_read(void *ctx, uint64_t off, void *buf, size_t len) {
    memdev *m = ctx;
    if (m->detached) return -EIO;
    if (off + len > m->size) return -EINVAL;
    memcpy(buf, m->cur + off, len);
    return 0;
}

static int m_write(void *ctx, uint64_t off, const void *buf, size_t len) {
    memdev *m = ctx;
    if (m->detached || m->fail_writes) return -EIO;
    if (off + len > m->size) return -EINVAL;
    m->nwrites++;
    if (m->writes_left == 0) return 0;
    if (m->writes_left > 0) m->writes_left--;
    memcpy(m->cur + off, buf, len);
    if (m->nlog == m->caplog) {
        m->caplog = m->caplog ? m->caplog * 2 : 256;
        m->log = realloc(m->log, m->caplog * sizeof(wlog));
    }
    wlog *w = &m->log[m->nlog++];
    w->off = off;
    w->len = (uint32_t)len;
    w->data = malloc(len);
    memcpy(w->data, buf, len);
    return 0;
}

static void log_clear(memdev *m) {
    for (size_t i = 0; i < m->nlog; i++) free(m->log[i].data);
    m->nlog = 0;
}

static int m_flush(void *ctx) {
    memdev *m = ctx;
    if (m->detached) return -EIO;
    if (m->writes_left == 0) return 0; // power is gone: nothing becomes durable
    memcpy(m->disk, m->cur, m->size);
    log_clear(m);
    return 0;
}

// Parallel writes: the data is only taken at m_write_wait, so a caller that
// reused buf before waiting would write garbage and fail the checks.
static int m_write_start(void *ctx, uint64_t off, const void *buf, size_t len) {
    memdev *m = ctx;
    CHECK(!m->pending, "write_start while a write is pending");
    m->pending = true;
    m->p_off = off;
    m->p_buf = buf;
    m->p_len = len;
    return 0;
}

static int m_write_wait(void *ctx) {
    memdev *m = ctx;
    CHECK(m->pending, "write_wait without write_start");
    m->pending = false;
    return m_write(ctx, m->p_off, m->p_buf, m->p_len);
}

static const denfs_dev_ops m_ops = {.read = m_read, .write = m_write, .flush = m_flush};
static const denfs_dev_ops m_ops_async = {
    .read = m_read, .write = m_write, .flush = m_flush, .write_start = m_write_start, .write_wait = m_write_wait};

// Second pass: parallel writes, a tiny read cache, and read-ahead and
// write-back calls between operations
static bool variant;

// Power loss: unflushed writes land partially, sector by sector, in any order.
static void m_crash(memdev *m) {
    memcpy(m->cur, m->disk, m->size);
    for (size_t i = 0; i < m->nlog; i++) {
        wlog *w = &m->log[i];
        for (uint32_t s = 0; s < w->len; s += SECTOR)
            if (rndn(2)) memcpy(m->cur + w->off + s, w->data + s, SECTOR);
    }
    log_clear(m);
    memcpy(m->disk, m->cur, m->size);
    m->writes_left = -1;
}

static memdev *m_new(uint64_t size) {
    memdev *m = calloc(1, sizeof(*m));
    m->size = size;
    m->cur = calloc(1, size);
    m->disk = calloc(1, size);
    m->writes_left = -1;
    return m;
}

static void m_free(memdev *m) {
    log_clear(m);
    free(m->log);
    free(m->cur);
    free(m->disk);
    free(m);
}

static denfs_dev m_dev(memdev *m, const char *name) {
    denfs_dev d = {.ops = variant ? &m_ops_async : &m_ops, .ctx = m, .size = m->size};
    snprintf(d.name, sizeof(d.name), "%s", name);
    return d;
}

// Flip a byte in every copy of a block range on one device (both views).
static void m_rot(memdev *m, uint64_t off, size_t len) {
    for (size_t i = 0; i < len; i += 97) {
        m->cur[off + i] ^= 0x5a;
        m->disk[off + i] ^= 0x5a;
    }
}

// ---- Environment ------------------------------------------------------------------------

static int64_t fake_time = 1700000000;
static int64_t t_now(void *ctx, uint32_t *ns) {
    if (ns) *ns = 0;
    return fake_time;
}
static void t_random(void *ctx, void *buf, size_t len) {
    for (size_t i = 0; i < len; i++) ((uint8_t *)buf)[i] = (uint8_t)rnd();
}
static int log_errors;
static bool quiet_errors;
static void t_log(void *ctx, int level, const char *msg) {
    if (level == DENFS_LOG_ERR) log_errors++;
    if (level == DENFS_LOG_ERR && !quiet_errors) fprintf(stderr, "  [err] %s\n", msg);
    if (getenv("DENFS_VERBOSE")) fprintf(stderr, "  [%d] %s\n", level, msg);
}
static const denfs_env env = {t_now, t_random, t_log, NULL};

// ---- Model --------------------------------------------------------------------------------

#define MAXE 64
typedef struct ment {
    char path[64];
    bool dir;
    uint8_t *data;
    size_t size;
} ment;

typedef struct model {
    ment e[MAXE];
    int n;
} model;

static void model_free(model *m) {
    for (int i = 0; i < m->n; i++) free(m->e[i].data);
    m->n = 0;
}

static void model_copy(model *dst, const model *src) {
    model_free(dst);
    *dst = *src;
    for (int i = 0; i < src->n; i++) {
        dst->e[i].data = src->e[i].size ? malloc(src->e[i].size) : NULL;
        if (src->e[i].size) memcpy(dst->e[i].data, src->e[i].data, src->e[i].size);
    }
}

static int model_find(model *m, const char *path) {
    for (int i = 0; i < m->n; i++)
        if (!strcmp(m->e[i].path, path)) return i;
    return -1;
}

static void split(const char *path, char *dir, const char **name) {
    const char *s = strrchr(path, '/');
    size_t n = (size_t)(s - path);
    memcpy(dir, path, n);
    dir[n] = 0;
    if (n == 0) strcpy(dir, "/");
    *name = s + 1;
}

static uint64_t resolve_dir(denfs *fs, const char *path, const char **name) {
    char dir[64];
    split(path, dir, name);
    uint64_t ino;
    OK(denfs_resolve(fs, dir, &ino));
    return ino;
}

// Check the filesystem against the model: every entry, contents, and nothing extra.
typedef struct cnt_ctx {
    int n;
} cnt_ctx;
static int count_cb(void *ctx, const char *name, uint64_t ino, uint32_t mode, uint64_t next) {
    ((cnt_ctx *)ctx)->n++;
    return 0;
}

static void verify(denfs *fs, model *m, const char *when) {
    static uint8_t buf[1 << 20];
    for (int i = 0; i < m->n; i++) {
        ment *e = &m->e[i];
        uint64_t ino;
        int r = denfs_resolve(fs, e->path, &ino);
        CHECK(r == 0, "%s: %s missing (%d)", when, e->path, r);
        denfs_stat st;
        OK(denfs_getattr(fs, ino, &st));
        CHECK(S_ISDIR(st.mode) == e->dir, "%s: %s type", when, e->path);
        if (e->dir) {
            cnt_ctx c = {0};
            OK(denfs_readdir(fs, ino, 0, count_cb, &c));
            int want = 0;
            size_t pl = strlen(e->path);
            for (int j = 0; j < m->n; j++)
                if (!strncmp(m->e[j].path, e->path, pl) && m->e[j].path[pl] == '/' && !strchr(m->e[j].path + pl + 1, '/'))
                    want++;
            CHECK(c.n == want, "%s: %s has %d entries, want %d", when, e->path, c.n, want);
            continue;
        }
        CHECK(st.size == e->size, "%s: %s size %llu, want %zu", when, e->path, (unsigned long long)st.size, e->size);
        long got = denfs_read(fs, ino, 0, buf, sizeof(buf));
        CHECK(got == (long)e->size, "%s: %s read %ld, want %zu", when, e->path, got, e->size);
        CHECK(e->size == 0 || memcmp(buf, e->data, e->size) == 0, "%s: %s content differs", when, e->path);
    }
    cnt_ctx c = {0};
    OK(denfs_readdir(fs, DENFS_ROOT_INO, 0, count_cb, &c));
    int want = 0;
    for (int j = 0; j < m->n; j++)
        if (!strchr(m->e[j].path + 1, '/')) want++;
    CHECK(c.n == want, "%s: root has %d entries, want %d", when, c.n, want);
}

// Like verify, but returns false instead of failing.
static bool matches(denfs *fs, model *m) {
    static uint8_t buf[1 << 20];
    for (int i = 0; i < m->n; i++) {
        uint64_t ino;
        denfs_stat st;
        if (denfs_resolve(fs, m->e[i].path, &ino) || denfs_getattr(fs, ino, &st)) return false;
        if (S_ISDIR(st.mode) != m->e[i].dir) return false;
        if (m->e[i].dir) continue;
        long got = denfs_read(fs, ino, 0, buf, sizeof(buf));
        if (got != (long)m->e[i].size || (got && memcmp(buf, m->e[i].data, (size_t)got))) return false;
    }
    cnt_ctx c = {0};
    denfs_readdir(fs, DENFS_ROOT_INO, 0, count_cb, &c);
    int want = 0;
    for (int j = 0; j < m->n; j++)
        if (!strchr(m->e[j].path + 1, '/')) want++;
    return c.n == want;
}

// A write-back job (denfs_wb_*) that random_op moves one step at a time, so
// that other operations run between its steps.
static denfs *wb_fs;
static int wb_step; // 0: none, 1: begun, 2: written
static long wb_jobs;
static void wb_advance(denfs *fs) {
    if (wb_fs != fs) wb_step = 0; // remounted (or crashed) with one running
    wb_fs = fs;
    if (wb_step == 0) {
        int r = denfs_wb_begin(fs);
        CHECK(r >= 0, "wb_begin: %d", r);
        wb_step = r;
        wb_jobs += r;
    } else if (wb_step == 1) {
        denfs_wb_io(fs);
        wb_step = 2;
    } else {
        int r = denfs_wb_end(fs);
        CHECK(r >= 0, "wb_end: %d", r);
        wb_step = 0;
    }
}
static void wb_settle(denfs *fs) {
    if (wb_fs != fs) wb_step = 0;
    while (wb_step) wb_advance(fs);
}

static void fsck_clean(denfs *fs, const char *when) {
    wb_settle(fs); // its reserved blocks aren't in the tree yet
    int before = log_errors;
    long p = denfs_fsck(fs);
    CHECK(p == 0 && log_errors == before, "%s: fsck found %ld problems", when, p);
}

// One random operation, applied to both the filesystem and the model.
static void random_op(denfs *fs, model *m, size_t maxsize) {
    static uint8_t buf[1 << 20];
    if (variant && m->n && rndn(4) == 0) {
        // What tinyden's storage task does between SFTP requests
        ment *e = &m->e[rndn(m->n)];
        uint64_t ino;
        if (!e->dir && denfs_resolve(fs, e->path, &ino) == 0)
            denfs_prefetch(fs, ino, rndn(e->size + 1));
        if (rndn(2))
            CHECK(denfs_writeback(fs, (int)rndn(3)) >= 0, "writeback failed");
        else
            wb_advance(fs);
    }
    int op = (int)rndn(100);
    if (m->n == 0 || op < 15) {
        if (m->n >= MAXE - 1) return;
        // create a file or dir in root or in a random dir
        char parent[64] = "";
        int dirs[MAXE], nd = 0;
        for (int i = 0; i < m->n; i++)
            if (m->e[i].dir && strlen(m->e[i].path) < 40) dirs[nd++] = i;
        if (nd && rndn(2)) strcpy(parent, m->e[dirs[rndn(nd)]].path);
        char path[64];
        snprintf(path, sizeof(path), "%s/%c%u", parent, rndn(4) ? 'f' : 'd', (unsigned)rndn(1000));
        if (model_find(m, path) >= 0) return;
        bool dir = strrchr(path, '/')[1] == 'd';
        const char *name;
        uint64_t pino = resolve_dir(fs, path, &name), ino;
        if (getenv("TRACE")) fprintf(stderr, "create %s\n", path);
        if (dir)
            OK(denfs_mkdir(fs, pino, name, 0755, &ino));
        else
            OK(denfs_create(fs, pino, name, 0644, &ino));
        ment *e = &m->e[m->n++];
        memset(e, 0, sizeof(*e));
        strcpy(e->path, path);
        e->dir = dir;
        return;
    }
    int i = (int)rndn(m->n);
    ment *e = &m->e[i];
    uint64_t ino;
    OK(denfs_resolve(fs, e->path, &ino));
    if (op < 55 && !e->dir) {
        // write at a random place, sometimes far out (sparse), sometimes appending
        size_t off = rndn(3) == 0 ? e->size : rndn(e->size + 70000);
        size_t len = rndn(4) == 0 ? rndn(200000) : rndn(3000);
        if (off + len > maxsize) return;
        for (size_t k = 0; k < len; k++) buf[k] = (uint8_t)rnd();
        if (getenv("TRACE")) fprintf(stderr, "write %s ino %llu off %zu len %zu (size %zu)\n", e->path, (unsigned long long)ino, off, len, e->size);
        long w = denfs_write(fs, ino, off, buf, len);
        CHECK(w == (long)len, "write %s returned %ld", e->path, w);
        if (len && off + len > e->size) {
            e->data = realloc(e->data, off + len);
            memset(e->data + e->size, 0, off + len - e->size);
            e->size = off + len;
        }
        memcpy(e->data + off, buf, len);
    } else if (op < 65 && !e->dir) {
        size_t ns = rndn(3) == 0 ? 0 : rndn(e->size + 100000);
        if (ns > maxsize) return;
        denfs_stat st = {.size = ns};
        if (getenv("TRACE")) fprintf(stderr, "truncate %s ino %llu to %zu (size %zu)\n", e->path, (unsigned long long)ino, ns, e->size);
        OK(denfs_setattr(fs, ino, DENFS_SET_SIZE, &st));
        e->data = realloc(e->data, ns ? ns : 1);
        if (ns > e->size) memset(e->data + e->size, 0, ns - e->size);
        e->size = ns;
    } else if (op < 75) {
        // delete (dirs only when empty)
        const char *name;
        uint64_t pino = resolve_dir(fs, e->path, &name);
        if (e->dir) {
            size_t pl = strlen(e->path);
            bool empty = true;
            for (int j = 0; j < m->n; j++)
                if (!strncmp(m->e[j].path, e->path, pl) && m->e[j].path[pl] == '/') empty = false;
            if (getenv("TRACE")) fprintf(stderr, "rmdir %s\n", e->path);
            int r = denfs_rmdir(fs, pino, name);
            CHECK(empty ? r == 0 : r == -ENOTEMPTY, "rmdir %s: %d", e->path, r);
            if (!empty) return;
        } else {
            if (getenv("TRACE")) fprintf(stderr, "unlink %s\n", e->path);
            OK(denfs_unlink(fs, pino, name));
        }
        free(e->data);
        m->e[i] = m->e[--m->n];
    } else if (op < 85) {
        // rename into root or another dir, possibly over an existing file
        char newpath[64];
        int dirs[MAXE], nd = 0;
        for (int j = 0; j < m->n; j++)
            if (m->e[j].dir && j != i && strlen(m->e[j].path) < 40 &&
                strncmp(m->e[j].path, e->path, strlen(e->path)) != 0)
                dirs[nd++] = j;
        const char *parent = nd && rndn(2) ? m->e[dirs[rndn(nd)]].path : "";
        int over = -1;
        if (!e->dir && rndn(3) == 0) {
            int j = (int)rndn(m->n);
            if (!m->e[j].dir && j != i) over = j;
        }
        if (over >= 0)
            strcpy(newpath, m->e[over].path);
        else
            snprintf(newpath, sizeof(newpath), "%s/%c%u", parent, e->dir ? 'd' : 'f', (unsigned)rndn(1000));
        if (over < 0 && model_find(m, newpath) >= 0) return;
        if (!strcmp(newpath, e->path)) return;
        const char *on, *nn;
        uint64_t op_ino = resolve_dir(fs, e->path, &on), np_ino = resolve_dir(fs, newpath, &nn);
        if (getenv("TRACE")) fprintf(stderr, "rename %s -> %s\n", e->path, newpath);
        OK(denfs_rename(fs, op_ino, on, np_ino, nn, 0));
        // update model paths (entry and, for dirs, everything below it)
        char old[64];
        strcpy(old, e->path);
        size_t ol = strlen(old);
        if (over >= 0) {
            free(m->e[over].data);
            m->e[over] = m->e[--m->n];
            if (i == m->n) i = over;
        }
        for (int j = 0; j < m->n; j++) {
            if (!strcmp(m->e[j].path, old)) {
                strcpy(m->e[j].path, newpath);
            } else if (!strncmp(m->e[j].path, old, ol) && m->e[j].path[ol] == '/') {
                char tmp[128];
                snprintf(tmp, sizeof(tmp), "%s%s", newpath, m->e[j].path + ol);
                if (strlen(tmp) >= 64) {
                    fprintf(stderr, "path too long in test\n");
                    exit(1);
                }
                strcpy(m->e[j].path, tmp);
            }
        }
    } else if (!e->dir) {
        // read a random range
        size_t off = rndn(e->size + 10), len = rndn(150000);
        if (getenv("TRACE")) fprintf(stderr, "read %s\n", e->path);
        long r = denfs_read(fs, ino, off, buf, len);
        size_t want = off >= e->size ? 0 : (len < e->size - off ? len : e->size - off);
        CHECK(r == (long)want, "read %s returned %ld, want %zu", e->path, r, want);
        CHECK(want == 0 || memcmp(buf, e->data + off, want) == 0, "read %s content", e->path);
    }
}

// ---- Tests ----------------------------------------------------------------------------------

#define DEVSIZE (64ull << 20)

static denfs *mount2(memdev *a, memdev *b, const denfs_mount_opts *o) {
    denfs_dev d[2];
    int n = 0;
    if (a) d[n++] = m_dev(a, "a");
    if (b) d[n++] = m_dev(b, "b");
    denfs_mount_opts mo = o ? *o : (denfs_mount_opts){0};
    if (variant) mo.rcache_chunks = 2;
    denfs *fs;
    int r = denfs_mount(d, n, &env, &mo, &fs);
    CHECK(r == 0, "mount: %d", r);
    return fs;
}

static void test_basic(void) {
    printf("basic ops, remounts, fsck\n");
    memdev *a = m_new(DEVSIZE), *b = m_new(DEVSIZE);
    denfs_dev d[2] = {m_dev(a, "a"), m_dev(b, "b")};
    OK(denfs_mkfs(d, 2, &env, &(denfs_mkfs_opts){.label = "test"}));
    denfs_mount_opts mo = {.cache_nodes = 16, .wcache_chunks = 2, .max_dirty_nodes = 64};
    denfs *fs = mount2(a, b, &mo);
    model m = {0};
    for (int round = 0; round < 12; round++) {
        for (int k = 0; k < 150; k++) {
            random_op(fs, &m, 3 << 20);
            if (getenv("FSCK_EACH")) {
                OK(denfs_sync(fs));
                fsck_clean(fs, "after op");
            }
        }
        verify(fs, &m, "before sync");
        OK(denfs_sync(fs));
        fsck_clean(fs, "after sync");
        if (round % 3 == 2) {
            OK(denfs_unmount(fs));
            fs = mount2(a, b, &mo);
            verify(fs, &m, "after remount");
            fsck_clean(fs, "after remount");
        }
    }
    // The two members are byte-identical in every block the tree references.
    // (Superblock slots too, since both got every commit.)
    OK(denfs_unmount(fs));
    CHECK(memcmp(a->disk + 4096, b->disk + 4096, 9 * 4096) == 0, "superblocks differ");
    model_free(&m);
    m_free(a);
    m_free(b);
}

static void test_many_files(void) {
    printf("many files in one directory, deep tree, delete all\n");
    memdev *a = m_new(DEVSIZE);
    denfs_dev d = m_dev(a, "a");
    OK(denfs_mkfs(&d, 1, &env, NULL));
    denfs *fs;
    OK(denfs_mount(&d, 1, &env, &(denfs_mount_opts){.cache_nodes = 8}, &fs));
    char name[64];
    const int N = 5000;
    for (int i = 0; i < N; i++) {
        snprintf(name, sizeof(name), "file-with-a-longish-name-%06d", i);
        uint64_t ino;
        OK(denfs_create(fs, DENFS_ROOT_INO, name, 0644, &ino));
        if (i % 7 == 0) OK(denfs_write(fs, ino, 0, name, strlen(name)));
    }
    OK(denfs_sync(fs));
    fsck_clean(fs, "after creating");
    cnt_ctx c = {0};
    OK(denfs_readdir(fs, DENFS_ROOT_INO, 0, count_cb, &c));
    CHECK(c.n == N, "readdir found %d", c.n);
    for (int i = 0; i < N; i++) {
        snprintf(name, sizeof(name), "file-with-a-longish-name-%06d", (i * 7919) % N);
        OK(denfs_unlink(fs, DENFS_ROOT_INO, name));
    }
    OK(denfs_sync(fs));
    fsck_clean(fs, "after deleting");
    denfs_fsinfo sf;
    OK(denfs_statfs(fs, &sf));
    // Only the root leaf and nothing else should be left
    CHECK(sf.total_blocks - sf.free_blocks == 1, "%llu blocks still used",
          (unsigned long long)(sf.total_blocks - sf.free_blocks));
    OK(denfs_unmount(fs));
    m_free(a);
}

static void test_crash(int rounds) {
    printf("power loss, including in the middle of a commit (%d rounds)\n", rounds);
    memdev *a = m_new(DEVSIZE), *b = m_new(DEVSIZE);
    denfs_dev d[2] = {m_dev(a, "a"), m_dev(b, "b")};
    OK(denfs_mkfs(d, 2, &env, NULL));
    // No commits except explicit syncs
    denfs_mount_opts mo = {.cache_nodes = 32, .wcache_chunks = 64, .max_dirty_nodes = 1000000};
    denfs *fs = mount2(a, b, &mo);
    model m = {0}, synced = {0}, attempted = {0};
    for (int round = 0; round < rounds; round++) {
        for (int k = 0; k < 40; k++) random_op(fs, &m, 1 << 20);
        bool mid_commit = rndn(2);
        if (mid_commit) {
            // Power fails after a random number of writes into this commit
            model_copy(&attempted, &m);
            long left = (long)rndn(40);
            a->writes_left = left;
            b->writes_left = rndn(2) ? left : (long)rndn(40);
            denfs_sync(fs);
        }
        // Lose power: drop the fs without committing, then tear unflushed writes
        a->writes_left = b->writes_left = 0;
        quiet_errors = true;
        denfs_unmount(fs);
        quiet_errors = false;
        m_crash(a);
        m_crash(b);
        fs = mount2(a, b, &(denfs_mount_opts){.cache_nodes = 32, .wcache_chunks = 64, .max_dirty_nodes = 1000000,
                                              .allow_degraded = true});
        // Either the last sync or (if power failed mid-commit) the attempted one
        model *expect = mid_commit && matches(fs, &attempted) ? &attempted : &synced;
        verify(fs, expect, "after power loss");
        fsck_clean(fs, "after power loss");
        // Both members must be in sync again (or resilvering)
        OK(denfs_sync(fs));
        while (denfs_scrub_running(fs)) OK(denfs_scrub_step(fs, 64));
        model_copy(&m, expect);
        model_copy(&synced, expect);
        // Make some synced progress
        for (int k = 0; k < 30; k++) random_op(fs, &m, 1 << 20);
        OK(denfs_sync(fs));
        model_copy(&synced, &m);
    }
    OK(denfs_unmount(fs));
    model_free(&m);
    model_free(&synced);
    model_free(&attempted);
    m_free(a);
    m_free(b);
}

static void test_bitrot(void) {
    printf("bit rot on one member is repaired; on both it is reported\n");
    memdev *a = m_new(DEVSIZE), *b = m_new(DEVSIZE);
    denfs_dev d[2] = {m_dev(a, "a"), m_dev(b, "b")};
    OK(denfs_mkfs(d, 2, &env, NULL));
    denfs *fs = mount2(a, b, NULL);
    model m = {0};
    for (int k = 0; k < 200; k++) random_op(fs, &m, 2 << 20);
    // Plus ~20 MiB in known files, so most rot lands on data
    static uint8_t big[1 << 20];
    for (int f = 0; f < 20 && m.n < MAXE; f++) {
        ment *e = &m.e[m.n++];
        memset(e, 0, sizeof(*e));
        snprintf(e->path, sizeof(e->path), "/big%d", f);
        e->size = sizeof(big) - (size_t)f * 1000;
        e->data = malloc(e->size);
        for (size_t k = 0; k < e->size; k++) e->data[k] = (uint8_t)rnd();
        uint64_t ino;
        OK(denfs_create(fs, DENFS_ROOT_INO, e->path + 1, 0644, &ino));
        OK(denfs_write(fs, ino, 0, e->data, e->size));
    }
    (void)big;
    OK(denfs_unmount(fs));

    // Rot 200 random blocks on a, 200 others on b (never the same block)
    uint64_t nblocks = DEVSIZE / 4096;
    uint8_t *hit = calloc(nblocks, 1);
    for (int k = 0; k < 400; k++) {
        uint64_t blk = 9 + rndn(nblocks - 9);
        if (hit[blk]) continue;
        hit[blk] = 1;
        m_rot(k % 2 ? a : b, blk * 4096, 4096);
    }
    // Also rot some superblock slots and the member header copy on a
    m_rot(a, 4096 * 3, 512);
    quiet_errors = true;
    fs = mount2(a, b, NULL);
    OK(denfs_scrub_start(fs));
    while (denfs_scrub_step(fs, 16) == 0) {
    }
    denfs_status st;
    denfs_get_status(fs, &st);
    size_t total = 0;
    for (int i = 0; i < m.n; i++) total += m.e[i].size;
    printf("  model: %d entries, %zu bytes\n", m.n, total);
    printf("  scrub: %llu items, %llu repaired, %llu unrecoverable\n", (unsigned long long)st.scrub_items,
           (unsigned long long)st.scrub_repaired, (unsigned long long)st.scrub_unrecoverable);
    CHECK(st.scrub_unrecoverable == 0, "unrecoverable");
    CHECK(st.scrub_repaired > 50, "scrub repaired too little");
    verify(fs, &m, "after scrub");
    // A second scrub finds nothing, and visits each chunk and node exactly once
    // whatever the step size
    uint64_t items16 = st.scrub_items;
    OK(denfs_scrub_start(fs));
    while (denfs_scrub_step(fs, 1000) == 0) {
    }
    denfs_get_status(fs, &st);
    CHECK(st.scrub_items == items16, "scrub visited %llu items with budget 1000, %llu with 16",
          (unsigned long long)st.scrub_items, (unsigned long long)items16);
    size_t want_chunks = 0;
    for (int i = 0; i < m.n; i++)
        if (m.e[i].size > 512) want_chunks += (m.e[i].size + 65535) / 65536;
    CHECK(st.scrub_items < want_chunks + want_chunks / 4 + 20,
          "scrub visited %llu items for ~%zu chunks", (unsigned long long)st.scrub_items, want_chunks);
    CHECK(st.scrub_repaired == 0 && st.scrub_unrecoverable == 0, "second scrub repaired %llu",
          (unsigned long long)st.scrub_repaired);
    fsck_clean(fs, "after scrub");
    OK(denfs_unmount(fs));

    // a alone and b alone each hold everything now
    fs = mount2(a, NULL, &(denfs_mount_opts){.readonly = true});
    verify(fs, &m, "a alone after scrub");
    denfs_unmount(fs);
    fs = mount2(NULL, b, &(denfs_mount_opts){.readonly = true});
    verify(fs, &m, "b alone after scrub");
    denfs_unmount(fs);

    // Rot the same data block on both: that file reads EIO, the rest is fine
    fs = mount2(a, b, NULL);
    int victim = -1;
    for (int i = 0; i < m.n; i++)
        if (!m.e[i].dir && m.e[i].size > 4096) victim = i;
    CHECK(victim >= 0, "no victim");
    uint64_t ino;
    OK(denfs_resolve(fs, m.e[victim].path, &ino));
    OK(denfs_unmount(fs));
    // find a data block of that file by diffing: write pattern, find it on disk
    // (simpler: rot every block that differs between an image with and without the file
    // is complex; instead rot all blocks whose first bytes match the file's first bytes)
    int rotted = 0;
    for (uint64_t blk = 9; blk < nblocks; blk++) {
        if (memcmp(a->cur + blk * 4096, m.e[victim].data, 64) == 0) {
            m_rot(a, blk * 4096, 4096);
            m_rot(b, blk * 4096, 4096);
            rotted++;
        }
    }
    CHECK(rotted > 0, "didn't find the victim's data");
    fs = mount2(a, b, NULL);
    static uint8_t buf[1 << 20];
    long r = denfs_read(fs, ino, 0, buf, 4096);
    CHECK(r == -EIO, "read of doubly rotted block returned %ld", r);
    denfs_get_status(fs, &st);
    CHECK(st.unrecoverable > 0, "unrecoverable not counted");
    quiet_errors = false;
    OK(denfs_unmount(fs));
    free(hit);
    model_free(&m);
    m_free(a);
    m_free(b);
}

static void test_degraded(void) {
    printf("degraded mode, re-attach, resilver, replace, split brain\n");
    memdev *a = m_new(DEVSIZE), *b = m_new(DEVSIZE);
    denfs_dev d[2] = {m_dev(a, "a"), m_dev(b, "b")};
    OK(denfs_mkfs(d, 2, &env, NULL));
    denfs *fs = mount2(a, b, NULL);
    model m = {0};
    for (int k = 0; k < 200; k++) random_op(fs, &m, 2 << 20);
    OK(denfs_sync(fs));

    // b is unplugged while running: writes carry on with a
    quiet_errors = true;
    b->detached = true;
    for (int k = 0; k < 200; k++) random_op(fs, &m, 2 << 20);
    OK(denfs_sync(fs));
    denfs_status st;
    denfs_get_status(fs, &st);
    CHECK(st.degraded && !st.devs[1].present && st.devs[1].state == DENFS_DEV_MISSING, "b not marked missing");
    OK(denfs_unmount(fs));
    quiet_errors = false;

    // Boot with only b (stale): it must not mount a stale view as current...
    // b alone believes it's fine, so it mounts read-only (a is missing unexpectedly)
    b->detached = false;
    fs = mount2(NULL, b, NULL);
    denfs_get_status(fs, &st);
    CHECK(st.readonly, "stale member alone mounted read-write");
    denfs_unmount(fs);

    // Boot with a only: read-only by default since b was ... missing already (expected), so rw is fine
    fs = mount2(a, NULL, NULL);
    denfs_get_status(fs, &st);
    CHECK(!st.readonly, "a alone (b known missing) mounted read-only");
    verify(fs, &m, "a alone");
    // b comes back: attach and resilver
    denfs_dev db = m_dev(b, "b");
    OK(denfs_attach(fs, &db));
    for (int k = 0; k < 50; k++) {
        random_op(fs, &m, 2 << 20);
        denfs_scrub_step(fs, 8);
    }
    while (denfs_scrub_step(fs, 64) == 0) {
    }
    OK(denfs_sync(fs));
    denfs_get_status(fs, &st);
    CHECK(!st.degraded && st.devs[1].state == DENFS_DEV_ACTIVE, "b not back in sync (state %d)", st.devs[1].state);
    OK(denfs_unmount(fs));
    fs = mount2(NULL, b, &(denfs_mount_opts){.readonly = true});
    verify(fs, &m, "b alone after resilver");
    denfs_unmount(fs);

    // Replace a with a blank device
    memdev *c = m_new(DEVSIZE);
    quiet_errors = true;
    fs = mount2(NULL, b, &(denfs_mount_opts){.allow_degraded = true});
    quiet_errors = false;
    denfs_dev dc = m_dev(c, "c");
    OK(denfs_replace(fs, 0, &dc));
    while (denfs_scrub_step(fs, 64) == 0) {
    }
    OK(denfs_unmount(fs));
    fs = mount2(c, NULL, &(denfs_mount_opts){.readonly = true});
    verify(fs, &m, "replacement alone");
    denfs_unmount(fs);
    // The old a is no longer a member
    quiet_errors = true;
    fs = mount2(a, b, NULL);
    denfs_get_status(fs, &st);
    quiet_errors = false;
    CHECK(st.devs[0].present == false, "replaced member came back");
    denfs_unmount(fs);

    // Split brain: b and c each mounted alone, degraded, and written
    quiet_errors = true;
    fs = mount2(NULL, b, &(denfs_mount_opts){.allow_degraded = true});
    for (int k = 0; k < 10; k++) random_op(fs, &m, 1 << 20);
    OK(denfs_unmount(fs));
    fs = mount2(c, NULL, &(denfs_mount_opts){.allow_degraded = true});
    uint64_t ino;
    OK(denfs_create(fs, DENFS_ROOT_INO, "only-on-c", 0644, &ino));
    OK(denfs_sync(fs));
    OK(denfs_create(fs, DENFS_ROOT_INO, "only-on-c2", 0644, &ino));
    OK(denfs_sync(fs)); // c is now at a higher generation than b
    OK(denfs_unmount(fs));
    fs = mount2(c, b, NULL);
    denfs_get_status(fs, &st);
    quiet_errors = false;
    int div = (st.devs[0].diverged) + (st.devs[1].diverged);
    CHECK(div == 1, "split brain not detected");
    denfs_unmount(fs);

    model_free(&m);
    m_free(a);
    m_free(b);
    m_free(c);
}

static void test_open_unlink(void) {
    printf("unlinked while open, and orphan cleanup after a crash\n");
    memdev *a = m_new(DEVSIZE);
    denfs_dev d = m_dev(a, "a");
    OK(denfs_mkfs(&d, 1, &env, NULL));
    denfs *fs;
    OK(denfs_mount(&d, 1, &env, NULL, &fs));
    uint64_t ino;
    static uint8_t buf[300000];
    for (size_t i = 0; i < sizeof(buf); i++) buf[i] = (uint8_t)i;
    OK(denfs_create(fs, DENFS_ROOT_INO, "x", 0644, &ino));
    OK(denfs_write(fs, ino, 0, buf, sizeof(buf)));
    OK(denfs_open(fs, ino));
    OK(denfs_unlink(fs, DENFS_ROOT_INO, "x"));
    OK(denfs_sync(fs));
    static uint8_t out[300000];
    CHECK(denfs_read(fs, ino, 0, out, sizeof(out)) == (long)sizeof(out) && !memcmp(out, buf, sizeof(buf)),
          "open file unreadable after unlink");
    fsck_clean(fs, "orphan pending");
    // crash with it still open
    OK(denfs_sync(fs));
    a->writes_left = 0;
    denfs_unmount(fs);
    m_crash(a);
    OK(denfs_mount(&d, 1, &env, NULL, &fs));
    fsck_clean(fs, "after orphan cleanup");
    denfs_fsinfo sf;
    OK(denfs_statfs(fs, &sf));
    CHECK(sf.total_blocks - sf.free_blocks == 1, "orphan not cleaned (%llu used)",
          (unsigned long long)(sf.total_blocks - sf.free_blocks));
    OK(denfs_unmount(fs));
    m_free(a);
}

// Overwriting a file that fills most of the disk must work without the caller
// syncing: the old copy's blocks have to come back before the new one runs
// out of room.
static void test_overwrite_full(void) {
    printf("overwrite a file that fills most of the disk\n");
    memdev *a = m_new(16 << 20), *b = m_new(16 << 20);
    denfs_dev d[2] = {m_dev(a, "a"), m_dev(b, "b")};
    OK(denfs_mkfs(d, 2, &env, NULL));
    denfs *fs = mount2(a, b, NULL);
    denfs_fsinfo sf;
    OK(denfs_statfs(fs, &sf));
    size_t size = (size_t)(sf.avail_blocks * sf.block_size * 92 / 100);
    uint8_t *buf = malloc(size), *out = malloc(size);
    uint64_t ino;
    OK(denfs_create(fs, DENFS_ROOT_INO, "big", 0644, &ino));
    for (int round = 0; round < 4; round++) {
        for (size_t i = 0; i < size; i++) buf[i] = (uint8_t)(i * 7 + round);
        OK(denfs_setattr(fs, ino, DENFS_SET_SIZE, &(denfs_stat){.size = 0}));
        for (size_t off = 0; off < size; off += 32768) {
            size_t n = size - off < 32768 ? size - off : 32768;
            long w = denfs_write(fs, ino, off, buf + off, n);
            CHECK(w == (long)n, "round %d: write at %zu: %ld", round, off, w);
        }
        CHECK(denfs_read(fs, ino, 0, out, size) == (long)size && !memcmp(buf, out, size), "round %d: bad data",
              round);
        // Committed, the old copy is in the on-disk tree and its blocks
        // can't be reused until the next commit.
        OK(denfs_sync(fs));
    }
    OK(denfs_sync(fs));
    fsck_clean(fs, "after overwrites");
    OK(denfs_unmount(fs));
    free(buf);
    free(out);
    m_free(a);
    m_free(b);
}

// Write-back outside the lock: the chunk changes between begin and end.
static void test_wb_stale(void) {
    printf("write-back of a chunk that changes while it is written\n");
    memdev *a = m_new(DEVSIZE), *b = m_new(DEVSIZE);
    denfs_dev d[2] = {m_dev(a, "a"), m_dev(b, "b")};
    OK(denfs_mkfs(d, 2, &env, NULL));
    denfs_mount_opts mo = {.wcache_chunks = 4};
    static uint8_t one[DENFS_CHUNK_SIZE], two[DENFS_CHUNK_SIZE], out[2 * DENFS_CHUNK_SIZE];
    memset(one, 1, sizeof(one));
    memset(two, 2, sizeof(two));
    for (int c = 0; c < 6; c++) {
        denfs *fs = mount2(a, b, &mo);
        uint64_t ino;
        char name[8];
        snprintf(name, sizeof(name), "f%d", c);
        OK(denfs_create(fs, DENFS_ROOT_INO, name, 0644, &ino));
        OK(denfs_write(fs, ino, 0, one, sizeof(one)));
        CHECK(denfs_wb_begin(fs) == 1, "case %d: nothing to write back", c);
        size_t want = DENFS_CHUNK_SIZE;
        const uint8_t *expect = one;
        switch (c) {
        case 0: break;                                                         // nothing happens
        case 1: OK(denfs_write(fs, ino, 0, two, sizeof(two))); expect = two; break; // rewritten (still cached)
        case 2: OK(denfs_write(fs, ino, 0, two, sizeof(two))); OK(denfs_sync(fs)); expect = two; break; // and stored
        case 3: OK(denfs_setattr(fs, ino, DENFS_SET_SIZE, &(denfs_stat){.size = 0})); want = 0; break;
        case 4: // truncated, then extended without writing: zeros, not the old data
            OK(denfs_setattr(fs, ino, DENFS_SET_SIZE, &(denfs_stat){.size = 0}));
            OK(denfs_setattr(fs, ino, DENFS_SET_SIZE, &(denfs_stat){.size = DENFS_CHUNK_SIZE}));
            expect = NULL;
            break;
        case 5: OK(denfs_unlink(fs, DENFS_ROOT_INO, name)); break;
        }
        denfs_wb_io(fs);
        OK(denfs_wb_end(fs));
        for (int pass = 0; pass < 2; pass++) {
            if (c == 5) {
                CHECK(denfs_lookup(fs, DENFS_ROOT_INO, name, &ino) == -ENOENT, "case %d: still there", c);
            } else {
                long n = denfs_read(fs, ino, 0, out, sizeof(out));
                CHECK(n == (long)want, "case %d pass %d: read %ld", c, pass, n);
                for (size_t i = 0; i < want; i++)
                    CHECK(out[i] == (expect ? expect[i] : 0), "case %d pass %d: byte %zu is %u", c, pass, i, out[i]);
            }
            OK(denfs_sync(fs));
            fsck_clean(fs, "after write-back");
            OK(denfs_unmount(fs));
            fs = mount2(a, b, &mo);
        }
        OK(denfs_unmount(fs));
    }
    m_free(a);
    m_free(b);
}

int main(int argc, char **argv) {
    rng_state = argc > 1 ? strtoull(argv[1], NULL, 0) : 0x1234567;
    int rounds = argc > 2 ? atoi(argv[2]) : 25;
    printf("seed %llu\n", rng_state);
    for (int pass = 0; pass < 2; pass++) {
        variant = pass == 1;
        if (variant) printf("again with parallel writes, a 2-chunk read cache, read-ahead and write-back\n");
        test_basic();
        test_many_files();
        test_open_unlink();
        test_overwrite_full();
        test_wb_stale();
        test_bitrot();
        test_degraded();
        test_crash(rounds);
    }
    printf("all tests passed (%ld write-back jobs between other operations)\n", wb_jobs);
    return 0;
}
