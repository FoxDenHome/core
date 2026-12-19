// Mirrored block I/O. Every block lives at the same address on every member.
// Reads take the first copy whose checksum matches and rewrite the copies that
// did not; writes go to every present member.
#include "denfs_int.h"

#include <stdio.h>

void dlog(denfs *fs, int level, const char *fmt, ...) {
    if (!fs->env.log) return;
    char msg[256];
    va_list ap;
    va_start(ap, fmt);
    vsnprintf(msg, sizeof(msg), fmt, ap);
    va_end(ap);
    fs->env.log(fs->env.ctx, level, msg);
}

int64_t now_s(denfs *fs, uint32_t *ns) {
    uint32_t n = 0;
    int64_t s = fs->env.now ? fs->env.now(fs->env.ctx, &n) : 0;
    if (ns) *ns = n;
    return s;
}

int io_live_devs(denfs *fs) {
    int n = 0;
    for (int i = 0; i < fs->ndevs; i++)
        if (fs->devs[i].present) n++;
    return n;
}

void io_fail_dev(denfs *fs, int i, const char *why) {
    fsdev *d = &fs->devs[i];
    if (!d->present) return;
    dlog(fs, DENFS_LOG_ERR, "member %d (%s) failed: %s; continuing without it", i, d->dev.name, why);
    d->present = false;
    fs->devgen++;
    d->state = DENFS_DEV_MISSING;
    // It may already have the superblock of the transaction being committed
    d->since_gen = fs->txn;
    fs->sb_dirty = true;
    if (io_live_devs(fs) == 0) {
        dlog(fs, DENFS_LOG_ERR, "no members left; filesystem failed");
        fs->failed = true;
    }
}

static int dev_read(denfs *fs, int i, const dfrag *frags, int nfrag, uint8_t *buf) {
    fsdev *d = &fs->devs[i];
    for (int f = 0; f < nfrag; f++) {
        size_t n = (size_t)frags[f].nblocks * fs->bs;
        int r = d->dev.ops->read(d->dev.ctx, frags[f].addr * fs->bs, buf, n);
        if (r < 0) return r;
        buf += n;
    }
    return 0;
}

static int dev_write(denfs *fs, int i, const dfrag *frags, int nfrag, const uint8_t *buf) {
    fsdev *d = &fs->devs[i];
    for (int f = 0; f < nfrag; f++) {
        size_t n = (size_t)frags[f].nblocks * fs->bs;
        int r = d->dev.ops->write(d->dev.ctx, frags[f].addr * fs->bs, buf, n);
        if (r < 0) return r;
        buf += n;
    }
    return 0;
}

static void repair(denfs *fs, int i, const dfrag *frags, int nfrag, const uint8_t *good) {
    if (fs->ro || !fs->devs[i].present) return;
    if (dev_write(fs, i, frags, nfrag, good) < 0) {
        fs->devs[i].write_errors++;
        io_fail_dev(fs, i, "write error while repairing");
        return;
    }
    fs->devs[i].repaired++;
    dlog(fs, DENFS_LOG_WARN, "repaired block %llu on member %d (%s)", (unsigned long long)frags[0].addr, i,
         fs->devs[i].dev.name);
}

// No member has a fully good copy. Different blocks of the extent may have
// rotted on different members, so try mixing blocks: where the copies agree
// keep that block, where they differ try each member's version. Returns 0 with
// the good data in out.
static int combine(denfs *fs, const dfrag *frags, int nfrag, uint32_t len, uint64_t csum, uint8_t *out) {
    size_t bytes = 0;
    for (int f = 0; f < nfrag; f++) bytes += (size_t)frags[f].nblocks * fs->bs;
    uint8_t *copies[DENFS_MAX_DEVS];
    int nc = 0, r = -EIO;
    for (int i = 0; i < fs->ndevs; i++) {
        if (!fs->devs[i].present) continue;
        uint8_t *c = d_malloc(bytes);
        if (!c) break;
        if (dev_read(fs, i, frags, nfrag, c) < 0) {
            free(c);
            continue;
        }
        copies[nc++] = c;
    }
    size_t nb = bytes / fs->bs;
    int diff[64], nd = 0;
    for (size_t b = 0; b < nb && nd < 64; b++) {
        for (int c = 1; c < nc; c++) {
            if (memcmp(copies[0] + b * fs->bs, copies[c] + b * fs->bs, fs->bs) != 0) {
                diff[nd++] = (int)b;
                break;
            }
        }
    }
    if (nc >= 2 && nd > 0) {
        uint64_t combos = 1;
        for (int j = 0; j < nd && combos <= 4096; j++) combos *= (uint64_t)nc;
        for (uint64_t k = 0; k < combos && combos <= 4096 && r; k++) {
            memcpy(out, copies[0], bytes);
            uint64_t sel = k;
            for (int j = 0; j < nd; j++) {
                int c = (int)(sel % (uint64_t)nc);
                sel /= (uint64_t)nc;
                memcpy(out + (size_t)diff[j] * fs->bs, copies[c] + (size_t)diff[j] * fs->bs, fs->bs);
            }
            if (denfs_xxh64(out, len, 0) == csum) r = 0;
        }
    }
    for (int c = 0; c < nc; c++) free(copies[c]);
    if (r == 0)
        dlog(fs, DENFS_LOG_WARN, "rebuilt block %llu from pieces of several members", (unsigned long long)frags[0].addr);
    return r;
}

// Read an extent (one or more fragments, `len` checksummed bytes) into buf.
int io_read_verified(denfs *fs, const dfrag *frags, int nfrag, uint32_t len, uint64_t csum, uint8_t *buf) {
    bool bad[DENFS_MAX_DEVS] = {0};
    int n = fs->ndevs;
    int start = fs->read_rr++ % (n ? n : 1);
    for (int k = 0; k < n; k++) {
        int i = (start + k) % n;
        fsdev *d = &fs->devs[i];
        if (!d->present) continue;
        if (dev_read(fs, i, frags, nfrag, buf) < 0) {
            d->read_errors++;
            bad[i] = true;
            continue;
        }
        if (denfs_xxh64(buf, len, 0) != csum) {
            d->csum_errors++;
            bad[i] = true;
            dlog(fs, DENFS_LOG_WARN, "checksum mismatch at block %llu on member %d (%s)",
                 (unsigned long long)frags[0].addr, i, d->dev.name);
            continue;
        }
        for (int j = 0; j < n; j++)
            if (bad[j]) repair(fs, j, frags, nfrag, buf);
        return 0;
    }
    if (combine(fs, frags, nfrag, len, csum, buf) == 0) {
        for (int j = 0; j < n; j++)
            if (bad[j]) repair(fs, j, frags, nfrag, buf);
        return 0;
    }
    fs->unrecoverable++;
    dlog(fs, DENFS_LOG_ERR, "no good copy of block %llu", (unsigned long long)frags[0].addr);
    return -EIO;
}

// Check every copy of an extent; rewrite the bad ones. Returns the number of
// copies repaired, or -EIO if no copy is good.
int io_scrub_extent(denfs *fs, const dfrag *frags, int nfrag, uint32_t len, uint64_t csum, uint8_t *buf) {
    bool bad[DENFS_MAX_DEVS] = {0};
    bool have_good = false;
    int nbad = 0;
    size_t bytes = 0;
    for (int f = 0; f < nfrag; f++) bytes += (size_t)frags[f].nblocks * fs->bs;
    for (int i = 0; i < fs->ndevs; i++) {
        fsdev *d = &fs->devs[i];
        if (!d->present) continue;
        uint8_t *dst = fs->scratch2;
        if (dev_read(fs, i, frags, nfrag, dst) < 0) {
            d->read_errors++;
        } else if (denfs_xxh64(dst, len, 0) != csum) {
            // A member being resilvered is expected to be wrong; don't count it as rot.
            if (d->state != DENFS_DEV_RESILVER) d->csum_errors++;
        } else {
            if (!have_good) memcpy(buf, dst, bytes);
            have_good = true;
            continue;
        }
        bad[i] = true;
        nbad++;
    }
    if (!have_good && combine(fs, frags, nfrag, len, csum, buf) == 0) have_good = true;
    if (!have_good) {
        fs->unrecoverable++;
        dlog(fs, DENFS_LOG_ERR, "scrub: no good copy of block %llu", (unsigned long long)frags[0].addr);
        return -EIO;
    }
    if (!nbad) return 0;
    int fixed = 0;
    for (int i = 0; i < fs->ndevs; i++) {
        if (!bad[i] || !fs->devs[i].present) continue;
        uint64_t before = fs->devs[i].repaired;
        if (fs->devs[i].state == DENFS_DEV_RESILVER) {
            // repair() logs every block; resilvering rewrites many, quietly
            if (!fs->ro && dev_write(fs, i, frags, nfrag, buf) < 0) {
                fs->devs[i].write_errors++;
                io_fail_dev(fs, i, "write error while resilvering");
            } else if (!fs->ro) {
                fs->devs[i].repaired++;
            }
        } else {
            repair(fs, i, frags, nfrag, buf);
        }
        if (fs->devs[i].repaired != before) fixed++;
    }
    return fixed;
}

// Writes to every present member: in parallel where the device can start a
// write and finish it later, else one after the other.
int io_write(denfs *fs, uint64_t addr, const void *buf, size_t nblocks) {
    if (fs->failed) return -EIO;
    dfrag f = {addr, (uint32_t)nblocks};
    bool started[DENFS_MAX_DEVS] = {0};
    for (int i = 0; i < fs->ndevs; i++) {
        fsdev *d = &fs->devs[i];
        if (!d->present || !d->dev.ops->write_start || !d->dev.ops->write_wait) continue;
        if (d->dev.ops->write_start(d->dev.ctx, addr * fs->bs, buf, nblocks * fs->bs) < 0) {
            d->write_errors++;
            io_fail_dev(fs, i, "write error");
        } else {
            started[i] = true;
        }
    }
    for (int i = 0; i < fs->ndevs; i++) {
        fsdev *d = &fs->devs[i];
        if (started[i] || !d->present) continue;
        if (dev_write(fs, i, &f, 1, buf) < 0) {
            d->write_errors++;
            io_fail_dev(fs, i, "write error");
        }
    }
    for (int i = 0; i < fs->ndevs; i++) {
        if (started[i] && fs->devs[i].dev.ops->write_wait(fs->devs[i].dev.ctx) < 0) {
            fs->devs[i].write_errors++;
            io_fail_dev(fs, i, "write error");
        }
    }
    return fs->failed ? -EIO : 0;
}

int io_flush(denfs *fs) {
    if (fs->failed) return -EIO;
    for (int i = 0; i < fs->ndevs; i++) {
        fsdev *d = &fs->devs[i];
        if (!d->present || !d->dev.ops->flush) continue;
        if (d->dev.ops->flush(d->dev.ctx) < 0) {
            d->write_errors++;
            io_fail_dev(fs, i, "flush error");
        }
    }
    return fs->failed ? -EIO : 0;
}
