// Scrub: walk the tree in key order, checking every copy of every metadata
// block and data chunk, and rewriting copies that are wrong. The same pass
// resilvers a member that is behind: its copies fail the check and get
// rewritten from a good one.
//
// The walk is incremental and the tree can change between steps. That is
// safe: new and copied-on-write blocks are written to every present member
// anyway, and blocks the walk hasn't reached yet are still referenced from
// keys at or after the cursor.
#include "denfs_int.h"

int denfs_scrub_start(denfs *fs) {
    if (fs->failed) return -EIO;
    fs->scrub_running = true;
    fs->scrub_cursor = mkkey(0, 0, 0);
    for (int i = 0; i < MAX_LEVELS; i++) fs->scrub_seen[i] = 0;
    fs->scrub_started = now_s(fs, NULL);
    fs->scrub_items = fs->scrub_bytes = fs->scrub_repaired = fs->scrub_unrecoverable = 0;
    dlog(fs, DENFS_LOG_INFO, "scrub started");
    return 0;
}

bool denfs_scrub_running(denfs *fs) { return fs->scrub_running; }

static void tally(denfs *fs, int r, uint64_t bytes) {
    fs->scrub_items++;
    fs->scrub_bytes += bytes;
    if (r > 0) fs->scrub_repaired += (uint64_t)r;
    if (r < 0) fs->scrub_unrecoverable++;
}

static void scrub_node(denfs *fs, dnode *n, uint64_t csum) {
    if (n->dirty) return; // not on disk yet; the commit writes it everywhere
    dfrag f = {n->addr, 1};
    tally(fs, io_scrub_extent(fs, &f, 1, fs->bs, csum, fs->scratch), fs->bs);
}

static void scrub_finish(denfs *fs) {
    fs->scrub_running = false;
    fs->scrub_finished = now_s(fs, NULL);
    fs->last_scrub_repaired = fs->scrub_repaired;
    fs->last_scrub_unrecoverable = fs->scrub_unrecoverable;
    // Members that were being resilvered now hold every block
    if (fs->scrub_unrecoverable == 0 && !fs->ro) {
        for (int i = 0; i < fs->ndevs; i++) {
            if (fs->devs[i].present && fs->devs[i].state == DENFS_DEV_RESILVER) {
                fs->devs[i].state = DENFS_DEV_ACTIVE;
                fs->devs[i].since_gen = 0;
                fs->sb_dirty = true;
                dlog(fs, DENFS_LOG_INFO, "member %d (%s) is in sync", i, fs->devs[i].dev.name);
            }
        }
        if (fs->sb_dirty) commit(fs);
    }
    dlog(fs, DENFS_LOG_INFO, "scrub done: %llu items, %llu MiB, %llu repaired, %llu unrecoverable",
         (unsigned long long)fs->scrub_items, (unsigned long long)(fs->scrub_bytes >> 20),
         (unsigned long long)fs->scrub_repaired, (unsigned long long)fs->scrub_unrecoverable);
}

int denfs_scrub_step(denfs *fs, int budget) {
    if (!fs->scrub_running) return 1;
    if (fs->failed) {
        fs->scrub_running = false;
        return -EIO;
    }
    // Unflushed metadata for clean nodes lives on disk; dirty ones are skipped.
    dpath p;
    int r = bt_search(fs, &fs->scrub_cursor, &p, 0, false);
    if (r < 0) {
        path_release(fs, &p);
        fs->scrub_running = false;
        return r;
    }
    // Metadata on the path, each block once per pass
    for (int l = p.top; l >= 0; l--) {
        dnode *n = p.n[l];
        if (fs->scrub_seen[l] == n->addr) continue;
        fs->scrub_seen[l] = n->addr;
        uint64_t csum = l == p.top ? fs->root_csum : ie_csum(p.n[l + 1], p.slot[l + 1]);
        scrub_node(fs, n, csum);
        budget--;
    }
    // Data chunks in this leaf from the cursor on
    dnode *leaf = p.n[0];
    int slot = p.slot[0];
    for (; slot < n_nitems(leaf) && budget > 0; slot++, budget--) {
        dkey k;
        li_key(leaf, slot, &k);
        if (k.type != T_CHUNK) continue;
        uint32_t len;
        dchunk c;
        const uint8_t *cd = li_data(leaf, slot, &len);
            chunk_decode(cd, len, &c);
        if (c.flags & CHUNK_INLINE || c.nfrag == 0) continue;
        int rr = io_scrub_extent(fs, c.frag, c.nfrag, c.len, c.csum, fs->scratch);
        if (rr < 0)
            dlog(fs, DENFS_LOG_ERR, "scrub: inode %llu bytes %llu+%u are lost on every member", (unsigned long long)k.obj,
                 (unsigned long long)k.off * DENFS_CHUNK_SIZE, c.len);
        tally(fs, rr, c.len);
    }
    bool done = false;
    if (slot < n_nitems(leaf)) {
        li_key(leaf, slot, &fs->scrub_cursor);
    } else {
        // Continue at the first key of the next leaf
        p.slot[0] = n_nitems(leaf) - 1;
        r = n_nitems(leaf) ? bt_next(fs, &p) : 1;
        if (r == 1) {
            done = true;
        } else if (r < 0) {
            path_release(fs, &p);
            fs->scrub_running = false;
            return r;
        } else {
            li_key(p.n[0], p.slot[0], &fs->scrub_cursor);
        }
    }
    path_release(fs, &p);
    if (done) {
        scrub_finish(fs);
        return 1;
    }
    return 0;
}
