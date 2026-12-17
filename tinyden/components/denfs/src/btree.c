// Copy-on-write B+tree holding every item of the filesystem.
//
// Searches that intend to modify (cow=true) copy every node on the path into
// the current transaction first. Inserts split full internal nodes on the
// way down, so a leaf split always has room in its parent; after any split
// the search starts over from the root.
//
// Internal entry i covers keys from key[i] up to (not including) key[i+1];
// keys below key[0] go to child 0.
#include "denfs_int.h"

void path_init(dpath *p) {
    memset(p, 0, sizeof(*p));
    p->top = -1;
}

void path_release(denfs *fs, dpath *p) {
    for (int i = 0; i < MAX_LEVELS; i++) {
        if (p->n[i]) node_put(fs, p->n[i]);
        p->n[i] = NULL;
    }
    p->top = -1;
}

static uint32_t leaf_free(dnode *n) { return n_data_start(n) - (NH_SIZE + (uint32_t)n_nitems(n) * LI_SIZE); }

static void leaf_insert_at(dnode *n, int slot, const dkey *k, const void *data, uint32_t len) {
    int cnt = n_nitems(n);
    uint8_t *base = li_ptr(n, slot);
    memmove(base + LI_SIZE, base, (size_t)(cnt - slot) * LI_SIZE);
    uint32_t ds = n_data_start(n) - len;
    if (len) memcpy(n->buf + ds, data, len);
    key_store(base, k);
    st16(base + KEY_SIZE, (uint16_t)ds);
    st16(base + KEY_SIZE + 2, (uint16_t)len);
    n_set_data_start(n, ds);
    n_set_nitems(n, cnt + 1);
}

static void leaf_delete_at(dnode *n, int slot) {
    int cnt = n_nitems(n);
    uint8_t *p = li_ptr(n, slot);
    uint32_t off = ld16(p + KEY_SIZE), len = ld16(p + KEY_SIZE + 2);
    uint32_t ds = n_data_start(n);
    if (len) {
        memmove(n->buf + ds + len, n->buf + ds, off - ds);
        for (int i = 0; i < cnt; i++) {
            if (i == slot) continue;
            uint8_t *q = li_ptr(n, i);
            uint32_t o = ld16(q + KEY_SIZE);
            if (o < off) st16(q + KEY_SIZE, (uint16_t)(o + len));
        }
        memset(n->buf + ds, 0, len);
    }
    memmove(p, p + LI_SIZE, (size_t)(cnt - slot - 1) * LI_SIZE);
    memset(li_ptr(n, cnt - 1), 0, LI_SIZE);
    n_set_data_start(n, ds + len);
    n_set_nitems(n, cnt - 1);
}

static void int_insert_at(dnode *n, int slot, const dkey *k, uint64_t addr, uint64_t csum, uint64_t gen) {
    int cnt = n_nitems(n);
    uint8_t *base = ie_ptr(n, slot);
    memmove(base + IE_SIZE, base, (size_t)(cnt - slot) * IE_SIZE);
    key_store(base, k);
    st64(base + KEY_SIZE, addr);
    st64(base + KEY_SIZE + 8, csum);
    st64(base + KEY_SIZE + 16, gen);
    n_set_nitems(n, cnt + 1);
}

static void int_delete_at(dnode *n, int slot) {
    int cnt = n_nitems(n);
    uint8_t *p = ie_ptr(n, slot);
    memmove(p, p + IE_SIZE, (size_t)(cnt - slot - 1) * IE_SIZE);
    memset(ie_ptr(n, cnt - 1), 0, IE_SIZE);
    n_set_nitems(n, cnt - 1);
}

static void first_key(dnode *n, dkey *k) {
    if (n_nitems(n) == 0) {
        *k = mkkey(0, 0, 0);
        return;
    }
    key_load(k, n_level(n) ? ie_ptr(n, 0) : li_ptr(n, 0));
}

// First slot whose key is >= k.
static int leaf_find(dnode *n, const dkey *k, bool *found) {
    int lo = 0, hi = n_nitems(n);
    while (lo < hi) {
        int mid = (lo + hi) / 2;
        dkey m;
        li_key(n, mid, &m);
        if (key_cmp(&m, k) < 0)
            lo = mid + 1;
        else
            hi = mid;
    }
    *found = false;
    if (lo < n_nitems(n)) {
        dkey m;
        li_key(n, lo, &m);
        *found = key_cmp(&m, k) == 0;
    }
    return lo;
}

// Last slot whose key is <= k, or 0.
static int int_find(dnode *n, const dkey *k) {
    int lo = 0, hi = n_nitems(n) - 1;
    while (lo < hi) {
        int mid = (lo + hi + 1) / 2;
        dkey m;
        key_load(&m, ie_ptr(n, mid));
        if (key_cmp(&m, k) <= 0)
            lo = mid;
        else
            hi = mid - 1;
    }
    return lo;
}

static int new_root(denfs *fs, dpath *p) {
    dnode *old = p->n[p->top];
    if (p->top + 1 >= MAX_LEVELS) return -ENOSPC;
    dnode *r;
    int e = node_new(fs, p->top + 1, &r);
    if (e) return e;
    dkey k;
    first_key(old, &k);
    int_insert_at(r, 0, &k, old->addr, 0, fs->txn);
    p->top++;
    p->n[p->top] = r;
    p->slot[p->top] = 0;
    fs->root_addr = r->addr;
    fs->root_level = p->top;
    return 0;
}

static int split_internal(denfs *fs, dpath *p, int level) {
    int e;
    if (level == p->top && (e = new_root(fs, p))) return e;
    dnode *n = p->n[level], *par = p->n[level + 1], *rt;
    if ((e = node_new(fs, level, &rt))) return e;
    int cnt = n_nitems(n), mid = cnt / 2;
    memcpy(ie_ptr(rt, 0), ie_ptr(n, mid), (size_t)(cnt - mid) * IE_SIZE);
    memset(ie_ptr(n, mid), 0, (size_t)(cnt - mid) * IE_SIZE);
    n_set_nitems(rt, cnt - mid);
    n_set_nitems(n, mid);
    dkey k;
    first_key(rt, &k);
    int_insert_at(par, p->slot[level + 1] + 1, &k, rt->addr, 0, fs->txn);
    node_put(fs, rt);
    return 0;
}

static int split_leaf(denfs *fs, dpath *p) {
    int e;
    if (p->top == 0 && (e = new_root(fs, p))) return e;
    dnode *n = p->n[0], *par = p->n[1], *rt;
    int cnt = n_nitems(n);
    if (cnt < 2) return -EFBIG; // can't happen with items capped at max_item
    if ((e = node_new(fs, 0, &rt))) return e;
    uint32_t total = 0, acc = 0;
    for (int i = 0; i < cnt; i++) {
        uint32_t len;
        li_data(n, i, &len);
        total += LI_SIZE + len;
    }
    int mid = 0;
    while (mid < cnt) {
        uint32_t len;
        li_data(n, mid, &len);
        acc += LI_SIZE + len;
        mid++;
        if (acc >= total / 2) break;
    }
    if (mid >= cnt) mid = cnt - 1;
    if (mid < 1) mid = 1;

    dnode tmp = {.buf = fs->nodetmp};
    memcpy(tmp.buf, n->buf, fs->bs);
    memset(n->buf + NH_SIZE, 0, fs->bs - NH_SIZE);
    n_set_nitems(n, 0);
    n_set_data_start(n, fs->bs);
    for (int i = 0; i < cnt; i++) {
        dkey k;
        uint32_t len;
        li_key(&tmp, i, &k);
        uint8_t *d = li_data(&tmp, i, &len);
        if (i < mid)
            leaf_insert_at(n, i, &k, d, len);
        else
            leaf_insert_at(rt, i - mid, &k, d, len);
    }
    dkey k;
    first_key(rt, &k);
    int_insert_at(par, p->slot[1] + 1, &k, rt->addr, 0, fs->txn);
    node_put(fs, rt);
    return 0;
}

int bt_search(denfs *fs, const dkey *k, dpath *p, int ins_len, bool cow) {
    int r;
    if (cow && (r = check_rw(fs))) return r;
again:
    path_init(p);
    dnode *n;
    if ((r = node_get(fs, fs->root_addr, fs->root_csum, fs->root_level, &n))) return r;
    if (cow) {
        if ((r = node_cow(fs, n))) {
            node_put(fs, n);
            return r;
        }
        fs->root_addr = n->addr;
    }
    int level = fs->root_level;
    p->top = level;
    for (;;) {
        p->n[level] = n;
        if (level > 0) {
            if (cow && ins_len > 0 && n_nitems(n) >= max_internal(fs) - 1) {
                r = split_internal(fs, p, level);
                path_release(fs, p);
                if (r) return r;
                goto again;
            }
            int slot = int_find(n, k);
            p->slot[level] = slot;
            dnode *c;
            if ((r = node_get(fs, ie_addr(n, slot), ie_csum(n, slot), level - 1, &c))) {
                path_release(fs, p);
                return r;
            }
            if (cow && !c->dirty) {
                if ((r = node_cow(fs, c))) {
                    node_put(fs, c);
                    path_release(fs, p);
                    return r;
                }
                st64(ie_ptr(n, slot) + KEY_SIZE, c->addr);
                st64(ie_ptr(n, slot) + KEY_SIZE + 16, fs->txn);
            }
            n = c;
            level--;
        } else {
            bool found;
            p->slot[0] = leaf_find(n, k, &found);
            if (cow && ins_len > 0 && leaf_free(n) < (uint32_t)ins_len) {
                r = split_leaf(fs, p);
                path_release(fs, p);
                if (r) return r;
                goto again;
            }
            return found ? 0 : 1;
        }
    }
}

// Move to slot 0 of the next leaf. 1 at the end of the tree.
static int next_leaf(denfs *fs, dpath *p) {
    int level = 1;
    while (level <= p->top && p->slot[level] + 1 >= n_nitems(p->n[level])) level++;
    if (level > p->top) return 1;
    p->slot[level]++;
    for (int l = level - 1; l >= 0; l--) {
        dnode *par = p->n[l + 1], *c;
        int s = p->slot[l + 1];
        int r = node_get(fs, ie_addr(par, s), ie_csum(par, s), l, &c);
        if (r) return r;
        node_put(fs, p->n[l]);
        p->n[l] = c;
        p->slot[l] = 0;
    }
    return 0;
}

int bt_next(denfs *fs, dpath *p) {
    p->slot[0]++;
    while (p->slot[0] >= n_nitems(p->n[0])) {
        int r = next_leaf(fs, p);
        if (r) return r;
    }
    return 0;
}

int bt_seek(denfs *fs, const dkey *k, dpath *p) {
    int r = bt_search(fs, k, p, 0, false);
    if (r < 0) return r;
    while (p->slot[0] >= n_nitems(p->n[0])) {
        r = next_leaf(fs, p);
        if (r) return r;
    }
    return 0;
}

int bt_get(denfs *fs, const dkey *k, void *buf, uint32_t cap, uint32_t *len) {
    dpath p;
    int r = bt_search(fs, k, &p, 0, false);
    if (r == 0) {
        uint32_t l;
        uint8_t *d = li_data(p.n[0], p.slot[0], &l);
        memcpy(buf, d, l < cap ? l : cap);
        if (len) *len = l;
    } else if (r == 1) {
        r = -ENOENT;
    }
    path_release(fs, &p);
    return r;
}

int bt_insert(denfs *fs, const dkey *k, const void *data, uint32_t len) {
    if (len > max_item(fs)) return -E2BIG;
    dpath p;
    int r = bt_search(fs, k, &p, LI_SIZE + (int)len, true);
    if (r == 0) r = -EEXIST;
    if (r == 1) {
        leaf_insert_at(p.n[0], p.slot[0], k, data, len);
        r = 0;
    }
    path_release(fs, &p);
    return r;
}

int bt_put(denfs *fs, const dkey *k, const void *data, uint32_t len) {
    if (len > max_item(fs)) return -E2BIG;
    dpath p;
    int r = bt_search(fs, k, &p, 0, true);
    if (r == 0) {
        uint32_t old;
        uint8_t *d = li_data(p.n[0], p.slot[0], &old);
        if (old == len) {
            memcpy(d, data, len);
            path_release(fs, &p);
            return 0;
        }
        path_release(fs, &p);
        if ((r = bt_delete(fs, k))) return r;
        return bt_insert(fs, k, data, len);
    }
    path_release(fs, &p);
    if (r < 0) return r;
    return bt_insert(fs, k, data, len);
}

// Shrink the tree while the root is an internal node with a single child.
static int collapse_root(denfs *fs) {
    while (fs->root_level > 0) {
        dnode *root;
        int r = node_get(fs, fs->root_addr, fs->root_csum, fs->root_level, &root);
        if (r) return r;
        int cnt = n_nitems(root);
        if (cnt > 1) {
            node_put(fs, root);
            return 0;
        }
        if (cnt == 1) {
            fs->root_addr = ie_addr(root, 0);
            fs->root_csum = ie_csum(root, 0);
            fs->root_level--;
            node_free(fs, root);
            node_put(fs, root);
            continue;
        }
        // Empty internal root: the tree is empty
        node_free(fs, root);
        node_put(fs, root);
        dnode *leaf;
        if ((r = node_new(fs, 0, &leaf))) return r;
        fs->root_addr = leaf->addr;
        fs->root_level = 0;
        node_put(fs, leaf);
    }
    return 0;
}

int bt_delete(denfs *fs, const dkey *k) {
    dpath p;
    int r = bt_search(fs, k, &p, -1, true);
    if (r == 1) r = -ENOENT;
    if (r < 0) {
        path_release(fs, &p);
        return r;
    }
    leaf_delete_at(p.n[0], p.slot[0]);
    int level = 0;
    while (level < p.top && n_nitems(p.n[level]) == 0) {
        node_free(fs, p.n[level]);
        int_delete_at(p.n[level + 1], p.slot[level + 1]);
        level++;
    }
    bool collapse = p.top > 0 && n_nitems(p.n[p.top]) <= 1;
    path_release(fs, &p);
    return collapse ? collapse_root(fs) : 0;
}

static int walk(denfs *fs, uint64_t addr, uint64_t csum, int level, int (*cb)(denfs *, dnode *, int, void *),
                void *ctx) {
    dnode *n;
    int r = node_get(fs, addr, csum, level, &n);
    if (r) return r;
    r = cb(fs, n, level, ctx);
    if (r == 0 && level > 0) {
        for (int i = 0; i < n_nitems(n) && r == 0; i++) r = walk(fs, ie_addr(n, i), ie_csum(n, i), level - 1, cb, ctx);
    }
    node_put(fs, n);
    return r;
}

int bt_walk(denfs *fs, int (*cb)(denfs *fs, dnode *n, int level, void *ctx), void *ctx) {
    return walk(fs, fs->root_addr, fs->root_csum, fs->root_level, cb, ctx);
}
