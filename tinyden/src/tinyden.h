#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#include "denfs.h"
#include "esp_err.h"
#include "esp_http_server.h"

/*
 * Counters for /metrics. Each is written by one task; word-sized, so a scrape
 * can read them without locking.
 */
typedef struct {
    /* storage.c */
    uint32_t sticks_attached;
    uint32_t stick_io_errors;
    uint32_t mounts;
    /* kanidm.c */
    uint32_t kanidm_requests;
    uint32_t kanidm_errors;
    /* sftp.c */
    uint32_t sftp_sessions_active;
    uint32_t sftp_sessions_total;
    uint32_t sftp_sessions_refused;
    uint32_t keys_rejected; /* key offers refused (a client may offer several) */
    /* web.c */
    uint32_t web_sessions;
    uint32_t web_logins_total;
    uint32_t web_logins_refused;
} td_status_t;

extern td_status_t g_td;

/* eth.c */
esp_err_t td_eth_start(void);
esp_err_t td_eth_wait_link(uint32_t timeout_ms);
/* Answer pings or not: off asks a switch with PoE auto power cycle for one. */
void td_eth_set_ping_replies(bool on);
bool td_eth_ping_replies(void);

/* clock.c */
void td_clock_start(void);
bool td_clock_synced(void);

/* storage.c: owns the USB sticks and the mounted filesystem. */
void td_storage_start(void);
/* Locks the filesystem and returns it, or NULL if nothing is mounted. Either
 * way, call td_storage_unlock() afterwards. mount_id (may be NULL) changes
 * with every mount. */
denfs *td_storage_lock(uint32_t *mount_id);
void td_storage_unlock(void);
/* densftp's io_hint: read ahead or write back in the background */
void td_storage_io_hint(void *ctx, uint32_t mount_id, uint64_t ino, uint64_t end, bool write);
/* Restarts in a row by the no-sticks watchdog */
uint32_t td_storage_watchdog_restarts(void);
/* Devices on the USB bus, the hub included; -1 if unknown */
int td_storage_usb_devices(void);
/* No stick has turned up, even after a watchdog restart (see usbrescue.c). */
bool td_storage_no_sticks_timed_out(void);

/* usbrescue.c */
void td_usb_rescue_start(void);
int td_usb_ports_wedged(void);
int td_usb_ports_wedged_total(void);
bool td_usb_power_cycle_wanted(void);

/* kanidm.c */
void td_kanidm_init(void);
/* May `user` log in with this SSH public key (wire-format blob)? */
bool td_kanidm_authorize(const char *user, const uint8_t *key, size_t key_len);
/* May `user` log in (the group check, without a key)? */
bool td_kanidm_allowed(const char *user);
/* Trades an OAuth2 authorization code (with its PKCE verifier) for an ID
 * token and puts its preferred_username into user, if the token is for us
 * and carries this nonce. */
bool td_kanidm_oauth_login(const char *code, const char *verifier, const char *redirect_uri, const char *nonce,
                           char *user, size_t cap);

/* sftp.c */
void td_sftp_start(void);
const char *td_sftp_host_key_fingerprint(void);

/* hwcrypto.c: AES-GCM on the AES engine, for wolfCrypt (and so SSH) */
void td_hwcrypto_start(void);
bool td_hwcrypto_active(void);

/* cert.c: the web UI's TLS key (made here, never leaves) and certificate */
void td_cert_init(void);
/* GET /cert/csr and POST /cert on the HTTP server */
void td_cert_register(httpd_handle_t server);
/* The key and certificate chain (PEM), or false if there's no certificate
 * for the key yet. Valid until POST /cert takes another one, which then
 * calls td_web_reload on the HTTP server's task. */
bool td_cert_get(const char **key_pem, const char **chain_pem);
/* When the certificate expires (Unix time), or 0 without one */
int64_t td_cert_expiry(void);

/* web.c: the web UI (HTTPS) */
void td_web_start(void);
/* (Re)starts the HTTPS server with the current certificate */
void td_web_reload(void);
/* GET / on the HTTP server: to the web UI, once it has a certificate */
void td_web_register_http(httpd_handle_t server);

/* metrics.c */
void td_metrics_start(void);

/* ota.c */
void td_ota_init(void);
void td_ota_register(httpd_handle_t server);
void td_ota_mark_valid(void);

/* secrets.c: build-time secrets, remembered in NVS (see secrets.c) */
/* Returns the secret or "" if none was ever set. */
const char *td_secret(const char *nvs_key, const char *build_value);
