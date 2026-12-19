/*
 * SFTP on CONFIG_TD_SFTP_PORT (IPv4 and IPv6): densftp, with keys checked
 * against Kanidm. One task per connection, up to CONFIG_TD_SFTP_MAX_SESSIONS.
 *
 * The Ed25519 host key is made at first boot and kept in NVS; its
 * fingerprint is logged and shown on /metrics.
 */
#include <string.h>

#include "esp_heap_caps.h"
#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "freertos/idf_additions.h"
#include "lwip/inet.h"
#include "lwip/sockets.h"
#include "nvs.h"
#include "sdkconfig.h"

#include "densftp.h"
#include "tinyden.h"

static const char *TAG = "sftp";

#define HOST_KEY_MAX 256
#define NVS_NAMESPACE "tinyden"
#define NVS_KEY "host_key"
#ifdef CONFIG_TD_SFTP_HOME_DIRS
#define HOME_DIRS true
#else
#define HOME_DIRS false
#endif

static char s_fingerprint[64];

typedef struct {
    int fd;
    char peer[48];
} conn_t;

static denfs *acquire(void *ctx, uint32_t *mount_id)
{
    return td_storage_lock(mount_id);
}

static void release(void *ctx)
{
    td_storage_unlock();
}

static bool authorize(void *ctx, const char *user, const char *type, const uint8_t *key, size_t len)
{
    bool ok = td_kanidm_authorize(user, key, len);
    if (!ok) {
        __atomic_fetch_add(&g_td.keys_rejected, 1, __ATOMIC_RELAXED);
    }
    return ok;
}

static void slog(void *ctx, int level, const char *msg)
{
    switch (level) {
    case DENFS_LOG_ERR: ESP_LOGE(TAG, "%s", msg); break;
    case DENFS_LOG_WARN: ESP_LOGW(TAG, "%s", msg); break;
    case DENFS_LOG_INFO: ESP_LOGI(TAG, "%s", msg); break;
    default: ESP_LOGD(TAG, "%s", msg); break;
    }
}

static esp_err_t load_host_key(uint8_t *der, size_t *len)
{
    nvs_handle_t nvs;
    esp_err_t err = nvs_open(NVS_NAMESPACE, NVS_READWRITE, &nvs);
    if (err != ESP_OK) {
        return err;
    }
    *len = HOST_KEY_MAX;
    err = nvs_get_blob(nvs, NVS_KEY, der, len);
    if (err == ESP_ERR_NVS_NOT_FOUND) {
        ESP_LOGI(TAG, "making a host key");
        if (densftp_make_host_key(der, HOST_KEY_MAX, len) != 0) {
            err = ESP_FAIL;
        } else if ((err = nvs_set_blob(nvs, NVS_KEY, der, *len)) == ESP_OK) {
            err = nvs_commit(nvs);
        }
    }
    nvs_close(nvs);
    return err;
}

static void conn_task(void *arg)
{
    conn_t *c = arg;
    densftp_serve(c->fd, c->peer);
    close(c->fd);
    free(c);
    __atomic_fetch_sub(&g_td.sftp_sessions_active, 1, __ATOMIC_RELAXED);
    vTaskDeleteWithCaps(NULL);
}

static void format_peer(const struct sockaddr_storage *a, char *out, size_t cap)
{
    if (a->ss_family == AF_INET) {
        inet_ntop(AF_INET, &((const struct sockaddr_in *)a)->sin_addr, out, cap);
    } else {
        inet_ntop(AF_INET6, &((const struct sockaddr_in6 *)a)->sin6_addr, out, cap);
    }
}

static void listen_task(void *arg)
{
    int ls = socket(AF_INET6, SOCK_STREAM, IPPROTO_TCP);
    int one = 1;
    setsockopt(ls, SOL_SOCKET, SO_REUSEADDR, &one, sizeof(one));
    /* lwIP: an IPv6 socket bound to :: takes IPv4 connections too */
    struct sockaddr_in6 addr = {.sin6_family = AF_INET6, .sin6_port = htons(CONFIG_TD_SFTP_PORT)};
    if (ls < 0 || bind(ls, (struct sockaddr *)&addr, sizeof(addr)) != 0 || listen(ls, 4) != 0) {
        ESP_LOGE(TAG, "can't listen on port %d", CONFIG_TD_SFTP_PORT);
        vTaskDelete(NULL);
        return;
    }
    ESP_LOGI(TAG, "listening on port %d, host key %s", CONFIG_TD_SFTP_PORT, s_fingerprint);
    for (;;) {
        struct sockaddr_storage peer;
        socklen_t plen = sizeof(peer);
        int fd = accept(ls, (struct sockaddr *)&peer, &plen);
        if (fd < 0) {
            vTaskDelay(pdMS_TO_TICKS(100));
            continue;
        }
        conn_t *c = calloc(1, sizeof(*c));
        if (!c || g_td.sftp_sessions_active >= CONFIG_TD_SFTP_MAX_SESSIONS) {
            g_td.sftp_sessions_refused++;
            ESP_LOGW(TAG, "too many connections; refusing one");
            free(c);
            close(fd);
            continue;
        }
        c->fd = fd;
        format_peer(&peer, c->peer, sizeof(c->peer));
        __atomic_fetch_add(&g_td.sftp_sessions_active, 1, __ATOMIC_RELAXED);
        g_td.sftp_sessions_total++;
        /*
         * The stack is in PSRAM: a session's is big, and internal RAM is what
         * TLS, hardware AES and the network run short of. A session never
         * writes flash, the one thing a task with its stack there can't do.
         */
        if (xTaskCreatePinnedToCoreWithCaps(conn_task, "sftp_conn", CONFIG_TD_SFTP_TASK_STACK, c, 5, NULL,
                                            tskNO_AFFINITY, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT) != pdPASS) {
            ESP_LOGE(TAG, "no memory for a connection task");
            __atomic_fetch_sub(&g_td.sftp_sessions_active, 1, __ATOMIC_RELAXED);
            close(fd);
            free(c);
        }
    }
}

void td_sftp_start(void)
{
    static uint8_t der[HOST_KEY_MAX];
    size_t len;
    if (load_host_key(der, &len) != ESP_OK) {
        ESP_LOGE(TAG, "no host key; SFTP is off");
        return;
    }
    densftp_host_key_fingerprint(der, len, s_fingerprint, sizeof(s_fingerprint));
    const densftp_config cfg = {
        .host_key = der,
        .host_key_len = len,
        .home_dirs = HOME_DIRS,
        .commit_on_close = true,
        .idle_timeout_s = CONFIG_TD_SFTP_IDLE_TIMEOUT_S,
        /* Clients pick the cipher by their own preference, and OpenSSH puts
         * ChaCha20-Poly1305 first: offer only what the AES engine
         * does (not AES-192), or it would never be used. */
        .ciphers = td_hwcrypto_active() ? "aes128-gcm@openssh.com,aes256-gcm@openssh.com" : NULL,
    };
    const densftp_ops ops = {
        .acquire = acquire, .release = release, .authorize = authorize, .log = slog, .io_hint = td_storage_io_hint};
    if (densftp_init(&cfg, &ops) != 0) {
        ESP_LOGE(TAG, "densftp init failed; SFTP is off");
        return;
    }
    xTaskCreateWithCaps(listen_task, "sftp_listen", 4096, NULL, 5, NULL, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
}

const char *td_sftp_host_key_fingerprint(void)
{
    return s_fingerprint;
}
