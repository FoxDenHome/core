// SSH server setup, public-key authentication and the per-connection SFTP
// loop (after wolfSSH's echoserver sftp_worker).
#include <errno.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/select.h>
#include <sys/socket.h>
#include <netinet/in.h>
#include <netinet/tcp.h>

#ifdef WOLFSSL_USER_SETTINGS
#include <wolfssl/wolfcrypt/settings.h>
#else
#include <wolfssl/options.h>
#endif
#include <wolfssh/keygen.h>
#include <wolfssh/ssh.h>
#include <wolfssh/wolfsftp.h>
#include <wolfssl/wolfcrypt/ed25519.h>
#include <wolfssl/wolfcrypt/asn_public.h>
#include <wolfssl/wolfcrypt/hash.h>

#include "densftp_int.h"

densftp_config dsf_cfg;
densftp_ops dsf_ops;
static WOLFSSH_CTX *s_ctx;

void dsf_log(int level, const char *fmt, ...) {
    if (!dsf_ops.log) return;
    char msg[256];
    va_list ap;
    va_start(ap, fmt);
    vsnprintf(msg, sizeof(msg), fmt, ap);
    va_end(ap);
    dsf_ops.log(dsf_ops.ctx, level, msg);
}

// ---- base64 -----------------------------------------------------------------------------

static const char B64[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

static int b64val(char c) {
    const char *p = c ? strchr(B64, c) : NULL;
    return p ? (int)(p - B64) : -1;
}

// Decode until whitespace or end. Returns the decoded length or -1.
static long b64_decode(const char *in, uint8_t *out, size_t cap) {
    size_t n = 0;
    uint32_t acc = 0;
    int bits = 0;
    for (; *in && *in != ' ' && *in != '\t' && *in != '\r' && *in != '\n'; in++) {
        if (*in == '=') continue;
        int v = b64val(*in);
        if (v < 0) return -1;
        acc = (acc << 6) | (uint32_t)v;
        bits += 6;
        if (bits >= 8) {
            bits -= 8;
            if (n >= cap) return -1;
            out[n++] = (uint8_t)(acc >> bits);
        }
    }
    return (long)n;
}

static void b64_encode_nopad(const uint8_t *in, size_t len, char *out) {
    size_t o = 0;
    for (size_t i = 0; i < len; i += 3) {
        uint32_t v = (uint32_t)in[i] << 16;
        if (i + 1 < len) v |= (uint32_t)in[i + 1] << 8;
        if (i + 2 < len) v |= in[i + 2];
        out[o++] = B64[(v >> 18) & 63];
        out[o++] = B64[(v >> 12) & 63];
        if (i + 1 < len) out[o++] = B64[(v >> 6) & 63];
        if (i + 2 < len) out[o++] = B64[v & 63];
    }
    out[o] = 0;
}

bool densftp_key_matches(const char *line, const uint8_t *key, size_t key_len) {
    // "type base64 [comment]"; options before the type aren't supported
    while (*line == ' ' || *line == '\t') line++;
    const char *sp = strchr(line, ' ');
    if (!sp) return false;
    while (*sp == ' ') sp++;
    uint8_t buf[1024];
    long n = b64_decode(sp, buf, sizeof(buf));
    return n > 0 && (size_t)n == key_len && memcmp(buf, key, key_len) == 0;
}

// ---- Host key ---------------------------------------------------------------------------

int densftp_make_host_key(uint8_t *der, size_t cap, size_t *len) {
    int r = wolfSSH_MakeEd25519Key(der, (word32)cap, 256);
    if (r < 0) return -EIO;
    *len = (size_t)r;
    return 0;
}

int densftp_host_key_fingerprint(const uint8_t *der, size_t len, char *out, size_t cap) {
    ed25519_key key;
    word32 idx = 0;
    uint8_t pub[ED25519_PUB_KEY_SIZE];
    word32 publen = sizeof(pub);
    if (wc_ed25519_init(&key) != 0) return -EIO;
    int r = wc_Ed25519PrivateKeyDecode(der, &idx, &key, (word32)len);
    if (r == 0) r = wc_ed25519_export_public(&key, pub, &publen);
    wc_ed25519_free(&key);
    if (r != 0) return -EINVAL;
    // SSH wire format: string "ssh-ed25519", string key
    uint8_t blob[4 + 11 + 4 + ED25519_PUB_KEY_SIZE];
    blob[0] = blob[1] = blob[2] = 0;
    blob[3] = 11;
    memcpy(blob + 4, "ssh-ed25519", 11);
    blob[15] = blob[16] = blob[17] = 0;
    blob[18] = (uint8_t)publen;
    memcpy(blob + 19, pub, publen);
    uint8_t digest[WC_SHA256_DIGEST_SIZE];
    if (wc_Sha256Hash(blob, sizeof(blob), digest) != 0) return -EIO;
    if (cap < 8 + 44) return -ENOSPC;
    strcpy(out, "SHA256:");
    b64_encode_nopad(digest, sizeof(digest), out + 7);
    return 0;
}

// ---- Authentication ------------------------------------------------------------------------

// The user name is also the home directory, so accept one spelling per
// account: Kanidm names are lowercase, and "Alice" or "alice@domain" would
// authenticate as alice but get a directory of their own.
bool densftp_valid_user(const char *u) {
    if (!*u || u[0] == '.' || u[0] == '-') return false;
    for (const char *p = u; *p; p++) {
        char c = *p;
        if (!((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-')) return false;
    }
    return true;
}

static int user_auth(byte type, WS_UserAuthData *d, void *ctx) {
    if (type != WOLFSSH_USERAUTH_PUBLICKEY) return WOLFSSH_USERAUTH_INVALID_AUTHTYPE;
    char user[DSF_USER_MAX];
    if (!d->username || d->usernameSz == 0 || d->usernameSz >= sizeof(user)) return WOLFSSH_USERAUTH_INVALID_USER;
    memcpy(user, d->username, d->usernameSz);
    user[d->usernameSz] = 0;
    if (!densftp_valid_user(user)) return WOLFSSH_USERAUTH_INVALID_USER;
    const WS_UserAuthData_PublicKey *pk = &d->sf.publicKey;
    if (pk->isCert || !pk->publicKey || !pk->publicKeyType) return WOLFSSH_USERAUTH_INVALID_PUBLICKEY;
    char ktype[64];
    if (pk->publicKeyTypeSz >= sizeof(ktype)) return WOLFSSH_USERAUTH_INVALID_PUBLICKEY;
    memcpy(ktype, pk->publicKeyType, pk->publicKeyTypeSz);
    ktype[pk->publicKeyTypeSz] = 0;
    if (!dsf_ops.authorize(dsf_ops.ctx, user, ktype, pk->publicKey, pk->publicKeySz)) {
        if (pk->hasSignature) dsf_log(DENFS_LOG_WARN, "%s: %s key not authorized", user, ktype);
        return WOLFSSH_USERAUTH_INVALID_PUBLICKEY;
    }
    return WOLFSSH_USERAUTH_SUCCESS;
}

static int auth_types(WOLFSSH *ssh, void *ctx) { return WOLFSSH_USERAUTH_PUBLICKEY; }

int densftp_init(const densftp_config *cfg, const densftp_ops *ops) {
    dsf_cfg = *cfg;
    dsf_ops = *ops;
    if (wolfSSH_Init() != WS_SUCCESS) return -EIO;
    s_ctx = wolfSSH_CTX_new(WOLFSSH_ENDPOINT_SERVER, NULL);
    if (!s_ctx) return -ENOMEM;
    wolfSSH_SetUserAuth(s_ctx, user_auth);
    wolfSSH_SetUserAuthTypes(s_ctx, auth_types);
    if (cfg->ciphers && wolfSSH_CTX_SetAlgoListCipher(s_ctx, cfg->ciphers) != WS_SUCCESS) {
        dsf_log(DENFS_LOG_ERR, "bad cipher list");
        return -EINVAL;
    }
    if (wolfSSH_CTX_UsePrivateKey_buffer(s_ctx, cfg->host_key, (word32)cfg->host_key_len, WOLFSSH_FORMAT_ASN1) !=
        WS_SUCCESS) {
        dsf_log(DENFS_LOG_ERR, "host key rejected");
        return -EINVAL;
    }
    return 0;
}

// ---- Connection loop ------------------------------------------------------------------------

enum { SEL_TIMEOUT, SEL_READY, SEL_ERROR };

static int wait_fd(int fd, bool write, int seconds) {
    fd_set set, err;
    FD_ZERO(&set);
    FD_ZERO(&err);
    FD_SET(fd, &set);
    FD_SET(fd, &err);
    struct timeval tv = {seconds, 0};
    int r = select(fd + 1, write ? NULL : &set, write ? &set : NULL, &err, &tv);
    if (r < 0) return errno == EINTR ? SEL_TIMEOUT : SEL_ERROR;
    if (r == 0) return SEL_TIMEOUT;
    if (FD_ISSET(fd, &err)) return SEL_ERROR;
    return SEL_READY;
}

static bool soft(int e) {
    return e == WS_WANT_READ || e == WS_WANT_WRITE || e == WS_CHAN_RXD || e == WS_REKEYING || e == WS_WINDOW_FULL;
}

static int sftp_loop(WOLFSSH *ssh, int fd) {
    int ret = wolfSSH_get_error(ssh), err = ret;
    int timeout = 1;
    unsigned idle = 0;
    uint8_t peek;

    while (err == WS_WANT_WRITE) {
        if (wait_fd(fd, true, 1) != SEL_READY) break;
        ret = wolfSSH_worker(ssh, NULL);
        err = wolfSSH_get_error(ssh);
    }
    for (;;) {
        if (ret == WS_WANT_WRITE || ret == WS_CHAN_RXD || wolfSSH_SFTP_PendingSend(ssh)) {
            ret = wolfSSH_SFTP_read(ssh);
            err = wolfSSH_get_error(ssh);
            timeout = ret == WS_REKEYING ? 1 : err == WS_WINDOW_FULL ? 60 : 0;
            if (soft(err)) ret = err;
            if (err == WS_WANT_WRITE || wolfSSH_SFTP_PendingSend(ssh)) {
                if (err == WS_WANT_WRITE && wait_fd(fd, true, 1) == SEL_ERROR) break;
                continue;
            }
            if (err == WS_EOF) return 0;
        }
        int sel = wait_fd(fd, false, timeout);
        if (sel == SEL_ERROR) break;
        if (sel == SEL_TIMEOUT) {
            timeout = 1;
            if (dsf_cfg.idle_timeout_s && ++idle >= dsf_cfg.idle_timeout_s) {
                dsf_log(DENFS_LOG_INFO, "idle timeout");
                break;
            }
        } else {
            idle = 0;
            ret = wolfSSH_worker(ssh, NULL);
            err = wolfSSH_get_error(ssh);
            if (ret == WS_REKEYING) {
                timeout = 1;
                continue;
            }
            if (err == WS_WANT_READ || err == WS_WANT_WRITE || err == WS_WINDOW_FULL) {
                timeout = 1;
                ret = err;
            }
            if (err == WS_EOF) {
                int p = wolfSSH_stream_peek(ssh, NULL, 1);
                if (p != WS_REKEYING && p <= 0) return 0;
            }
            if (ret != WS_SUCCESS && ret != WS_CHAN_RXD && ret != WS_EOF) {
                if (ret == WS_WANT_READ) continue;
                if (ret == WS_WANT_WRITE) {
                    ret = wolfSSH_worker(ssh, NULL);
                    continue;
                }
                break;
            }
        }
        ret = wolfSSH_stream_peek(ssh, &peek, 1);
        if (ret > 0) {
            ret = wolfSSH_SFTP_read(ssh);
            err = wolfSSH_get_error(ssh);
            timeout = ret == WS_REKEYING ? 1 : 0;
            if (soft(err)) ret = err;
            if (err == WS_EOF) return 0;
            continue;
        }
        if (ret == WS_REKEYING) {
            timeout = 1;
            continue;
        }
        if (ret < 0 && wolfSSH_get_error(ssh) == WS_EOF) return 0;
        if (ret == WS_FATAL_ERROR && wolfSSH_get_error(ssh) == 0) {
            WOLFSSH_CHANNEL *ch = wolfSSH_ChannelNext(ssh, NULL);
            if (ch && wolfSSH_ChannelGetEof(ch)) return 0;
        }
    }
    return -1;
}

int densftp_serve(int fd, const char *peer) {
    if (!s_ctx) return -EINVAL;
    dsf_session *s = calloc(1, sizeof(*s));
    WOLFSSH *ssh = s ? wolfSSH_new(s_ctx) : NULL;
    if (!ssh) {
        free(s);
        return -ENOMEM;
    }
    s->home = dsf_cfg.home_dirs;
    // SSH sends many small packets (window adjusts, SFTP status replies);
    // with Nagle they wait for the peer's delayed ACK, about 40 ms each.
    int one = 1;
    setsockopt(fd, IPPROTO_TCP, TCP_NODELAY, &one, sizeof(one));
    wolfSSH_set_fd(ssh, fd);
    wolfSSH_SetUserAuthCtx(ssh, s);
    wolfSSH_SetFilesystemHandle(ssh, s);

    int r = -1;
    int ret = wolfSSH_accept(ssh);
    while (ret != WS_SFTP_COMPLETE && ret != WS_SUCCESS &&
           (wolfSSH_get_error(ssh) == WS_WANT_READ || wolfSSH_get_error(ssh) == WS_WANT_WRITE)) {
        if (wait_fd(fd, wolfSSH_get_error(ssh) == WS_WANT_WRITE, 30) != SEL_READY) break;
        ret = wolfSSH_accept(ssh);
    }
    const char *user = wolfSSH_GetUsername(ssh);
    if (ret != WS_SFTP_COMPLETE) {
        // Authentication failures land here too; wolfSSH has already told the client.
        if (ret == WS_SUCCESS)
            dsf_log(DENFS_LOG_INFO, "%s (%s): no shell here, only the sftp subsystem", peer, user ? user : "?");
        else
            dsf_log(DENFS_LOG_INFO, "%s: session ended before sftp started (%d)", peer, wolfSSH_get_error(ssh));
    } else if (!user || strlen(user) >= sizeof(s->user)) {
        dsf_log(DENFS_LOG_ERR, "%s: no username after authentication", peer);
    } else {
        strcpy(s->user, user);
        int e = dsf_session_setup(s);
        if (e) {
            dsf_log(DENFS_LOG_ERR, "%s: can't set up the home directory of %s (%d)", peer, s->user, e);
        } else if (wolfSSH_SFTP_SetDefaultPath(ssh, "/") != WS_SUCCESS) {
            dsf_log(DENFS_LOG_ERR, "%s: can't set the default path", peer);
        } else {
            dsf_log(DENFS_LOG_INFO, "%s: sftp session for %s", peer, s->user);
            r = sftp_loop(ssh, fd);
            dsf_log(DENFS_LOG_INFO, "%s: %s logged out", peer, s->user);
        }
    }
    dsf_session_close_all(s);
    wolfSSH_shutdown(ssh);
    wolfSSH_free(ssh);
    free(s);
    return r;
}

densftp_fs *densftp_fs_open(const char *user) {
    if (!s_ctx || !densftp_valid_user(user) || strlen(user) >= DSF_USER_MAX) return NULL;
    dsf_session *s = calloc(1, sizeof(*s));
    if (!s) return NULL;
    strcpy(s->user, user);
    s->home = dsf_cfg.home_dirs;
    int e = dsf_session_setup(s);
    if (e) {
        dsf_log(DENFS_LOG_ERR, "can't set up the home directory of %s (%d)", user, e);
        free(s);
        return NULL;
    }
    return s;
}

void densftp_fs_close(densftp_fs *s) {
    if (!s) return;
    dsf_session_close_all(s);
    free(s);
}
