// denfs: a small copy-on-write filesystem that mirrors every block across
// 1-4 devices and checksums everything, so bit rot is detected on read and
// repaired from a good copy. Portable C, shared by the tinyden firmware
// (ESP-IDF) and the Linux tool (FUSE).
//
// The library is single-threaded: the caller serializes all calls on one
// denfs instance (the firmware holds a mutex, FUSE runs single-threaded).
// Every function that can fail returns 0 or a negative errno.
#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define DENFS_MAX_DEVS 4
#define DENFS_NAME_MAX 255
#define DENFS_ROOT_INO 1
#define DENFS_CHUNK_SIZE 65536u

typedef struct denfs denfs;

// A raw block device. Offsets and lengths are in bytes, always multiples of
// the filesystem block size (at least 4096).
typedef struct denfs_dev_ops {
    int (*read)(void *ctx, uint64_t off, void *buf, size_t len);
    int (*write)(void *ctx, uint64_t off, const void *buf, size_t len);
    int (*flush)(void *ctx); // make earlier writes durable
    // Optional, both or neither: start a write and return, then finish it.
    // denfs starts a write on every member before waiting for any, so the
    // members of a mirror are written in parallel. buf stays valid, and no
    // other call is made on the device, until write_wait returns the result.
    int (*write_start)(void *ctx, uint64_t off, const void *buf, size_t len);
    int (*write_wait)(void *ctx);
} denfs_dev_ops;

typedef struct denfs_dev {
    const denfs_dev_ops *ops;
    void *ctx;
    uint64_t size; // bytes
    char name[32]; // for logs and status only
} denfs_dev;

enum { DENFS_LOG_ERR, DENFS_LOG_WARN, DENFS_LOG_INFO, DENFS_LOG_DEBUG };

typedef struct denfs_env {
    // Wall clock, seconds since the epoch. NULL: timestamps are 0.
    int64_t (*now)(void *ctx, uint32_t *nsec);
    // Random bytes for UUIDs. Required by mkfs and replace.
    void (*random)(void *ctx, void *buf, size_t len);
    // NULL: no logging.
    void (*log)(void *ctx, int level, const char *msg);
    void *ctx;
} denfs_env;

typedef struct denfs_mkfs_opts {
    uint32_t block_size; // 0: pick from the device size (4 KiB up to 32 KiB)
    const char *label;   // up to 31 bytes, may be NULL
} denfs_mkfs_opts;

typedef struct denfs_mount_opts {
    bool readonly;
    // Mount read-write even though a member that was in sync is missing.
    // Without this the mount falls back to read-only, so two halves of a
    // mirror never get written separately (split brain).
    bool allow_degraded;
    size_t cache_nodes;     // clean metadata blocks kept in RAM (0: 256)
    size_t wcache_chunks;   // 64 KiB write-back buffers (0: 8)
    size_t rcache_chunks;   // verified 64 KiB chunks kept for reads (0: 4)
    size_t max_dirty_nodes; // commit when this many metadata blocks are dirty (0: 1024)
} denfs_mount_opts;

// Member states, as stored in the superblock.
enum {
    DENFS_DEV_EMPTY = 0,    // unused slot
    DENFS_DEV_ACTIVE = 1,   // in sync
    DENFS_DEV_MISSING = 2,  // gone since `since_gen`; needs a resilver to come back
    DENFS_DEV_RESILVER = 3, // being brought in sync by a scrub pass
};

typedef struct denfs_dev_status {
    int state;     // DENFS_DEV_*
    bool present;  // attached and taking writes
    bool diverged; // attached, but was written separately: ignored
    char name[32];
    uint8_t uuid[16];
    uint64_t since_gen;
    uint64_t read_errors, write_errors, csum_errors, repaired;
} denfs_dev_status;

typedef struct denfs_status {
    uint8_t fs_uuid[16];
    char label[32];
    uint64_t gen;
    uint32_t block_size;
    uint64_t total_blocks, free_blocks;
    uint64_t next_ino;
    bool readonly, degraded, failed;
    int ndevs;
    denfs_dev_status devs[DENFS_MAX_DEVS];
    uint64_t unrecoverable; // reads where no copy matched its checksum
    // Scrub
    bool scrub_running;
    int64_t scrub_started, scrub_finished; // wall clock; 0 = never
    uint64_t scrub_items, scrub_bytes, scrub_repaired, scrub_unrecoverable;
    uint64_t last_scrub_repaired, last_scrub_unrecoverable;
} denfs_status;

typedef struct denfs_stat {
    uint64_t ino;
    uint32_t mode; // S_IFDIR / S_IFREG / S_IFLNK | permissions
    uint32_t uid, gid, nlink;
    uint64_t size;
    uint64_t blocks; // 512-byte units, approximate
    int64_t atime, mtime, ctime, btime;
    uint32_t atime_ns, mtime_ns, ctime_ns, btime_ns;
} denfs_stat;

typedef struct denfs_statfs {
    uint32_t block_size;
    uint64_t total_blocks, free_blocks, avail_blocks;
} denfs_fsinfo;

// setattr mask
enum {
    DENFS_SET_MODE = 1 << 0,
    DENFS_SET_UID = 1 << 1,
    DENFS_SET_GID = 1 << 2,
    DENFS_SET_SIZE = 1 << 3,
    DENFS_SET_ATIME = 1 << 4,
    DENFS_SET_MTIME = 1 << 5,
};

// rename flags
enum {
    DENFS_RENAME_NOREPLACE = 1 << 0,
};

// Called for each directory entry. `next_cookie` resumes after this entry.
// Return nonzero to stop.
typedef int (*denfs_readdir_cb)(void *ctx, const char *name, uint64_t ino, uint32_t mode, uint64_t next_cookie);

// Format. All devices get the same layout; the filesystem is as big as the
// smallest one.
int denfs_mkfs(denfs_dev *devs, int ndevs, const denfs_env *env, const denfs_mkfs_opts *opts);

// Mount whichever members are present (at least one). Devices that belong to
// another filesystem are rejected.
int denfs_mount(denfs_dev *devs, int ndevs, const denfs_env *env, const denfs_mount_opts *opts, denfs **out);
int denfs_unmount(denfs *fs); // commits, then frees fs even on error

int denfs_sync(denfs *fs); // commit everything written so far
// Commit if anything is dirty and the last commit was at least `max_age_s`
// ago (per env->now). Cheap to call often.
int denfs_maybe_commit(denfs *fs, int max_age_s);

void denfs_get_status(denfs *fs, denfs_status *st);
int denfs_statfs(denfs *fs, denfs_fsinfo *st);

// Members. `attach` takes a device that belongs to this filesystem back
// (for example a stick that was unplugged and came back); it is resilvered
// by the next scrub, which this starts. `replace` formats `dev` as the member
// in `slot` (a missing one, or an empty slot to add a mirror) and resilvers it.
// `detach` drops a present member (it stops taking writes).
int denfs_attach(denfs *fs, denfs_dev *dev);
int denfs_replace(denfs *fs, int slot, denfs_dev *dev);
int denfs_detach(denfs *fs, int slot);

// Scrub: read every block on every member, check it, and rewrite bad copies
// from a good one. Incremental: call step until it returns 1. Each step does
// up to `budget` items (a chunk of file data or a metadata block).
int denfs_scrub_start(denfs *fs);
int denfs_scrub_step(denfs *fs, int budget);
bool denfs_scrub_running(denfs *fs);

// Namespace
int denfs_lookup(denfs *fs, uint64_t dir, const char *name, uint64_t *ino);
int denfs_resolve(denfs *fs, const char *path, uint64_t *ino); // absolute, "/" separated, no symlink following
int denfs_getattr(denfs *fs, uint64_t ino, denfs_stat *st);
int denfs_setattr(denfs *fs, uint64_t ino, int mask, const denfs_stat *st);
int denfs_create(denfs *fs, uint64_t dir, const char *name, uint32_t mode, uint64_t *ino);
int denfs_mkdir(denfs *fs, uint64_t dir, const char *name, uint32_t mode, uint64_t *ino);
int denfs_symlink(denfs *fs, uint64_t dir, const char *name, const char *target, uint64_t *ino);
int denfs_readlink(denfs *fs, uint64_t ino, char *buf, size_t size);
int denfs_unlink(denfs *fs, uint64_t dir, const char *name);
int denfs_rmdir(denfs *fs, uint64_t dir, const char *name);
int denfs_rename(denfs *fs, uint64_t odir, const char *oname, uint64_t ndir, const char *nname, int flags);
int denfs_readdir(denfs *fs, uint64_t dir, uint64_t cookie, denfs_readdir_cb cb, void *ctx);

// Files. open/release count open handles, so a file unlinked while open
// keeps its data until the last release (and is cleaned up at the next mount
// after a crash). read returns the number of bytes read (0 at EOF).
int denfs_open(denfs *fs, uint64_t ino);
int denfs_release(denfs *fs, uint64_t ino);
// Read ahead: load the chunk holding `off` into the read cache, unless it is
// cached already. Errors are ignored; the read that needs it will see them.
void denfs_prefetch(denfs *fs, uint64_t ino, uint64_t off);
// Write up to `max` dirty write-back chunks that are completely written to
// the members now rather than when they are evicted. Returns how many were
// written, or a negative errno.
int denfs_writeback(denfs *fs, int max);
// The same in three steps, so that the slow part (checksum, device writes) runs
// without the lock the caller keeps around denfs calls. One at a time.
// denfs_wb_begin, locked: copy the oldest such chunk and reserve blocks for it.
//   1 if it did, 0 if there's nothing to write back, or a negative errno.
// denfs_wb_io, not locked: checksum the copy and write it to every member.
//   Meanwhile other denfs calls may use the devices, so the host has to keep
//   a device to one call at a time (write_start to write_wait counting as one),
//   and must not unmount until denfs_wb_end.
// denfs_wb_end, locked: point the tree at the copy, unless the chunk was
//   written out, truncated or deleted in the meantime (then the copy is
//   dropped), and mark the cached chunk clean unless it was written to since.
int denfs_wb_begin(denfs *fs);
void denfs_wb_io(denfs *fs);
int denfs_wb_end(denfs *fs);
long denfs_read(denfs *fs, uint64_t ino, uint64_t off, void *buf, size_t len);
long denfs_write(denfs *fs, uint64_t ino, uint64_t off, const void *buf, size_t len);
int denfs_fsync(denfs *fs, uint64_t ino);

// Tools
uint64_t denfs_xxh64(const void *data, size_t len, uint64_t seed);
// Check the whole tree (structure, key order, references, block accounting)
// and print problems through env->log. Returns the number of problems found.
long denfs_fsck(denfs *fs);

#ifdef __cplusplus
}
#endif
