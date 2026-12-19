// densftp: an SFTP-only SSH server (wolfSSH) serving a denfs filesystem.
// Portable: the firmware and the Linux test server both use it. The caller
// accepts TCP connections and runs densftp_serve() for each one on its own
// thread.
#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#include "denfs.h"

#ifdef __cplusplus
extern "C" {
#endif

typedef struct densftp_ops {
    // Lock the filesystem for one operation and return it, or NULL if storage
    // is unavailable. Every acquire is followed by one release. *mount_id
    // must change whenever a different mount is returned: file handles from
    // an earlier mount then fail instead of touching the new one.
    denfs *(*acquire)(void *ctx, uint32_t *mount_id);
    void (*release)(void *ctx);
    // May `user` log in with this public key? `key` is the SSH wire-format
    // blob (what an authorized_keys line base64-encodes). Called up to twice
    // per attempt (query, then the signed request).
    bool (*authorize)(void *ctx, const char *user, const char *key_type, const uint8_t *key, size_t key_len);
    void (*log)(void *ctx, int level, const char *msg); // DENFS_LOG_* levels; may be NULL
    // May be NULL. Called, unlocked, after a file read (write false) or write
    // (true) that ended at `end` in inode `ino` of mount `mount_id`, so the
    // caller can read ahead (denfs_prefetch) or write back (denfs_writeback)
    // while the session is busy with the network.
    void (*io_hint)(void *ctx, uint32_t mount_id, uint64_t ino, uint64_t end, bool write);
    void *ctx;
} densftp_ops;

typedef struct densftp_config {
    const uint8_t *host_key; // DER, as made by densftp_make_host_key
    size_t host_key_len;
    // Confine each user to /<user> (created at first login). Otherwise all
    // users share the whole filesystem.
    bool home_dirs;
    // Commit when a written file is closed, so an upload the client saw
    // finish is on both sticks.
    bool commit_on_close;
    unsigned idle_timeout_s; // 0: none
    // Comma-separated ciphers to offer, kept by reference; NULL: wolfSSH's
    // defaults.
    const char *ciphers;
} densftp_config;

int densftp_init(const densftp_config *cfg, const densftp_ops *ops);
// Serve one connection until it closes. Does not close fd.
int densftp_serve(int fd, const char *peer);

// A new Ed25519 host key, DER encoded.
int densftp_make_host_key(uint8_t *der, size_t cap, size_t *len);
// OpenSSH-style "SHA256:..." fingerprint of the host key's public half.
int densftp_host_key_fingerprint(const uint8_t *der, size_t len, char *out, size_t cap);

// File access for another front end (tinyden's web UI), confined like an SFTP
// session of `user`: to /<user> with home_dirs (created if needed). Use the
// dsf_* calls of myFilesystem.h with it, as wolfSSH does. NULL if `user`
// isn't a valid account name or its home directory can't be made. Needs
// densftp_init first.
typedef struct dsf_session densftp_fs;
densftp_fs *densftp_fs_open(const char *user);
void densftp_fs_close(densftp_fs *fs); // closes the files it still has open
// Is `user` a name densftp takes (lowercase Kanidm names: also the home
// directory's)?
bool densftp_valid_user(const char *user);

// Helpers for authorize(): does an authorized_keys line ("type base64 [comment]")
// carry exactly this key blob?
bool densftp_key_matches(const char *line, const uint8_t *key, size_t key_len);

#ifdef __cplusplus
}
#endif
