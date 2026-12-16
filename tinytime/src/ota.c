/*
 * Over-the-air updates on the metrics HTTP server.
 *
 *   GET  /ota/nonce   returns a fresh single-use nonce (hex), valid 2 minutes
 *   POST /ota         body: the app image (firmware.bin)
 *                     X-Tinytime-Nonce: the nonce
 *                     X-Tinytime-Auth:  hex HMAC-SHA256(password, nonce ":" hex SHA-256(body))
 *
 * The password never crosses the network, and a captured request cannot be
 * replayed: the nonce is consumed by the first POST that names it. The
 * control panel (control.c) signs its requests the same way
 * (tt_ota_check_auth). The image
 * is streamed into the inactive OTA slot and only made bootable once the HMAC
 * checks out. tools/ota.py is the client.
 *
 * The password comes from TT_OTA_PASSWORD at build time and is kept in NVS,
 * so a build without it (a local serial flash) keeps the last one. With no
 * password anywhere, OTA is refused.
 *
 * Rollback: a new image boots as "pending verify". tt_ota_mark_valid() keeps
 * it; if the app restarts before that, the bootloader goes back to the old
 * image. A watchdog restarts a pending image that hangs before it is marked.
 */
#include <string.h>

#include "esp_app_desc.h"
#include "esp_http_server.h"
#include "esp_log.h"
#include "esp_ota_ops.h"
#include "esp_random.h"
#include "esp_system.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "nvs.h"
#include "psa/crypto.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "ota";

#define NONCE_BYTES 16
#define NONCE_TTL_US (120LL * 1000 * 1000)
#define SHA256_LEN 32
#define SHA256_BLOCK 64
#define PASSWORD_MAX 128
#define PENDING_VERIFY_TIMEOUT_MS (5 * 60 * 1000)
#define NVS_NAMESPACE "tinytime"
#define NVS_KEY "ota_pw"

static char s_password[PASSWORD_MAX + 1];
static char s_nonce[NONCE_BYTES * 2 + 1];
static int64_t s_nonce_expiry_us;
static SemaphoreHandle_t s_lock;
static esp_timer_handle_t s_verify_timer;

static void to_hex(const uint8_t *in, size_t len, char *out)
{
    static const char digits[] = "0123456789abcdef";
    for (size_t i = 0; i < len; i++) {
        out[2 * i] = digits[in[i] >> 4];
        out[2 * i + 1] = digits[in[i] & 0xF];
    }
    out[2 * len] = '\0';
}

static bool equal_ct(const char *a, const char *b, size_t len)
{
    uint8_t diff = 0;
    for (size_t i = 0; i < len; i++) {
        diff |= (uint8_t)a[i] ^ (uint8_t)b[i];
    }
    return diff == 0;
}

/* HMAC-SHA256 (RFC 2104) over two message parts. */
static bool hmac_sha256(const char *key, const void *m1, size_t m1_len, const void *m2, size_t m2_len,
                        uint8_t out[SHA256_LEN])
{
    uint8_t k[SHA256_BLOCK] = {0};
    size_t key_len = strlen(key), hlen;
    if (key_len > SHA256_BLOCK) {
        if (psa_hash_compute(PSA_ALG_SHA_256, (const uint8_t *)key, key_len, k, SHA256_LEN, &hlen) != PSA_SUCCESS) {
            return false;
        }
    } else {
        memcpy(k, key, key_len);
    }
    uint8_t pad[SHA256_BLOCK], inner[SHA256_LEN];
    psa_hash_operation_t op = PSA_HASH_OPERATION_INIT;

    for (int i = 0; i < SHA256_BLOCK; i++) pad[i] = k[i] ^ 0x36;
    if (psa_hash_setup(&op, PSA_ALG_SHA_256) != PSA_SUCCESS ||
        psa_hash_update(&op, pad, sizeof(pad)) != PSA_SUCCESS ||
        psa_hash_update(&op, m1, m1_len) != PSA_SUCCESS ||
        psa_hash_update(&op, m2, m2_len) != PSA_SUCCESS ||
        psa_hash_finish(&op, inner, sizeof(inner), &hlen) != PSA_SUCCESS) {
        psa_hash_abort(&op);
        return false;
    }
    for (int i = 0; i < SHA256_BLOCK; i++) pad[i] = k[i] ^ 0x5c;
    op = (psa_hash_operation_t)PSA_HASH_OPERATION_INIT;
    if (psa_hash_setup(&op, PSA_ALG_SHA_256) != PSA_SUCCESS ||
        psa_hash_update(&op, pad, sizeof(pad)) != PSA_SUCCESS ||
        psa_hash_update(&op, inner, sizeof(inner)) != PSA_SUCCESS ||
        psa_hash_finish(&op, out, SHA256_LEN, &hlen) != PSA_SUCCESS) {
        psa_hash_abort(&op);
        return false;
    }
    return true;
}

static void load_password(void)
{
    nvs_handle_t nvs;
    if (nvs_open(NVS_NAMESPACE, NVS_READWRITE, &nvs) != ESP_OK) {
        ESP_LOGE(TAG, "nvs open failed");
        return;
    }
#ifdef TT_OTA_PASSWORD
    _Static_assert(sizeof(TT_OTA_PASSWORD) - 1 <= PASSWORD_MAX, "TT_OTA_PASSWORD too long");
    char stored[PASSWORD_MAX + 1] = {0};
    size_t len = sizeof(stored);
    if (nvs_get_str(nvs, NVS_KEY, stored, &len) != ESP_OK || strcmp(stored, TT_OTA_PASSWORD) != 0) {
        if (nvs_set_str(nvs, NVS_KEY, TT_OTA_PASSWORD) == ESP_OK && nvs_commit(nvs) == ESP_OK) {
            ESP_LOGI(TAG, "stored the build's OTA password");
        }
    }
    strlcpy(s_password, TT_OTA_PASSWORD, sizeof(s_password));
#else
    size_t len = sizeof(s_password);
    if (nvs_get_str(nvs, NVS_KEY, s_password, &len) != ESP_OK) {
        s_password[0] = '\0';
    }
#endif
    nvs_close(nvs);
}

static esp_err_t nonce_get(httpd_req_t *req)
{
    uint8_t raw[NONCE_BYTES];
    esp_fill_random(raw, sizeof(raw));
    xSemaphoreTake(s_lock, portMAX_DELAY);
    to_hex(raw, sizeof(raw), s_nonce);
    s_nonce_expiry_us = esp_timer_get_time() + NONCE_TTL_US;
    char out[sizeof(s_nonce)];
    memcpy(out, s_nonce, sizeof(out));
    xSemaphoreGive(s_lock);
    httpd_resp_set_type(req, "text/plain");
    httpd_resp_set_hdr(req, "Cache-Control", "no-store");
    return httpd_resp_sendstr(req, out);
}

/* Takes the current nonce if it matches. Single use. */
static bool consume_nonce(const char *nonce)
{
    bool ok = false;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (s_nonce[0] && strlen(nonce) == strlen(s_nonce) && esp_timer_get_time() < s_nonce_expiry_us &&
        equal_ct(nonce, s_nonce, strlen(s_nonce))) {
        ok = true;
    }
    s_nonce[0] = '\0';
    xSemaphoreGive(s_lock);
    return ok;
}

/* Checks auth = hex HMAC-SHA256(password, nonce ":" hex digest). The nonce
 * must already have been consumed. */
static bool auth_matches(const char *nonce, const char *auth, const uint8_t digest[SHA256_LEN])
{
    char digest_hex[SHA256_LEN * 2 + 1], mac_hex[SHA256_LEN * 2 + 1], prefix[NONCE_BYTES * 2 + 2];
    uint8_t mac[SHA256_LEN];
    to_hex(digest, SHA256_LEN, digest_hex);
    snprintf(prefix, sizeof(prefix), "%s:", nonce);
    if (!hmac_sha256(s_password, prefix, strlen(prefix), digest_hex, strlen(digest_hex), mac)) {
        return false;
    }
    to_hex(mac, sizeof(mac), mac_hex);
    return strlen(auth) == SHA256_LEN * 2 && equal_ct(mac_hex, auth, SHA256_LEN * 2);
}

const char *tt_ota_check_auth(httpd_req_t *req, const void *body, size_t len)
{
    char nonce[NONCE_BYTES * 2 + 1] = {0};
    char auth[SHA256_LEN * 2 + 1] = {0};
    if (!s_password[0]) {
        return "no password configured";
    }
    if (httpd_req_get_hdr_value_str(req, "X-Tinytime-Nonce", nonce, sizeof(nonce)) != ESP_OK ||
        httpd_req_get_hdr_value_str(req, "X-Tinytime-Auth", auth, sizeof(auth)) != ESP_OK) {
        return "missing nonce or auth header";
    }
    if (!consume_nonce(nonce)) {
        return "stale or unknown nonce";
    }
    uint8_t digest[SHA256_LEN];
    size_t hlen;
    if (psa_hash_compute(PSA_ALG_SHA_256, body, len, digest, sizeof(digest), &hlen) != PSA_SUCCESS) {
        return "hash failed";
    }
    return auth_matches(nonce, auth, digest) ? NULL : "bad auth";
}

static esp_err_t fail(httpd_req_t *req, const char *status, const char *msg)
{
    ESP_LOGW(TAG, "update rejected: %s", msg);
    httpd_resp_set_status(req, status);
    httpd_resp_set_type(req, "text/plain");
    return httpd_resp_sendstr(req, msg);
}

static void restart_task(void *arg)
{
    vTaskDelay(pdMS_TO_TICKS(1000));
    esp_restart();
}

static esp_err_t ota_post(httpd_req_t *req)
{
    char nonce[NONCE_BYTES * 2 + 1] = {0};
    char auth[SHA256_LEN * 2 + 1] = {0};
    if (!s_password[0]) {
        return fail(req, "403 Forbidden", "no OTA password configured");
    }
    if (httpd_req_get_hdr_value_str(req, "X-Tinytime-Nonce", nonce, sizeof(nonce)) != ESP_OK ||
        httpd_req_get_hdr_value_str(req, "X-Tinytime-Auth", auth, sizeof(auth)) != ESP_OK ||
        strlen(auth) != SHA256_LEN * 2) {
        return fail(req, "400 Bad Request", "missing nonce or auth header");
    }
    if (!consume_nonce(nonce)) {
        return fail(req, "403 Forbidden", "stale or unknown nonce");
    }

    const esp_partition_t *part = esp_ota_get_next_update_partition(NULL);
    if (!part || req->content_len == 0 || req->content_len > part->size) {
        return fail(req, "400 Bad Request", "bad image size");
    }
    esp_ota_handle_t ota;
    if (esp_ota_begin(part, req->content_len, &ota) != ESP_OK) {
        return fail(req, "500 Internal Server Error", "esp_ota_begin failed");
    }

    psa_hash_operation_t hash = PSA_HASH_OPERATION_INIT;
    psa_hash_setup(&hash, PSA_ALG_SHA_256);
    char buf[2048];
    size_t remaining = req->content_len;
    while (remaining > 0) {
        int n = httpd_req_recv(req, buf, remaining < sizeof(buf) ? remaining : sizeof(buf));
        if (n == HTTPD_SOCK_ERR_TIMEOUT) {
            continue;
        }
        if (n <= 0 || psa_hash_update(&hash, (uint8_t *)buf, n) != PSA_SUCCESS ||
            esp_ota_write(ota, buf, n) != ESP_OK) {
            psa_hash_abort(&hash);
            esp_ota_abort(ota);
            return fail(req, "500 Internal Server Error", "receive or write failed");
        }
        remaining -= n;
    }

    uint8_t digest[SHA256_LEN];
    size_t hlen;
    char digest_hex[SHA256_LEN * 2 + 1];
    if (psa_hash_finish(&hash, digest, sizeof(digest), &hlen) != PSA_SUCCESS) {
        esp_ota_abort(ota);
        return fail(req, "500 Internal Server Error", "hash failed");
    }
    if (!auth_matches(nonce, auth, digest)) {
        esp_ota_abort(ota);
        return fail(req, "403 Forbidden", "bad auth");
    }
    to_hex(digest, sizeof(digest), digest_hex);

    if (esp_ota_end(ota) != ESP_OK) {
        return fail(req, "400 Bad Request", "image failed validation");
    }
    if (esp_ota_set_boot_partition(part) != ESP_OK) {
        return fail(req, "500 Internal Server Error", "set boot partition failed");
    }
    ESP_LOGW(TAG, "update written to %s (sha256 %s), restarting", part->label, digest_hex);
    httpd_resp_set_type(req, "text/plain");
    httpd_resp_sendstr(req, "ok, restarting\n");
    xTaskCreate(restart_task, "ota_restart", 2048, NULL, 5, NULL);
    return ESP_OK;
}

static void verify_timeout(void *arg)
{
    ESP_LOGE(TAG, "new image not marked valid in time, restarting to roll back");
    esp_restart();
}

void tt_ota_init(void)
{
    s_lock = xSemaphoreCreateMutex();
    psa_crypto_init();
    load_password();

    const esp_partition_t *running = esp_ota_get_running_partition();
    esp_ota_img_states_t state;
    if (esp_ota_get_state_partition(running, &state) == ESP_OK && state == ESP_OTA_IMG_PENDING_VERIFY) {
        ESP_LOGW(TAG, "running a new image from %s, pending verification", running->label);
        const esp_timer_create_args_t args = {.callback = verify_timeout, .name = "ota_verify"};
        if (esp_timer_create(&args, &s_verify_timer) == ESP_OK) {
            esp_timer_start_once(s_verify_timer, (uint64_t)PENDING_VERIFY_TIMEOUT_MS * 1000);
        }
    }
    ESP_LOGI(TAG, "version %s on %s, OTA %s", esp_app_get_description()->version, running->label,
             s_password[0] ? "enabled" : "disabled (no password)");
}

void tt_ota_mark_valid(void)
{
    if (s_verify_timer) {
        esp_timer_stop(s_verify_timer);
    }
    if (esp_ota_mark_app_valid_cancel_rollback() == ESP_OK && s_verify_timer) {
        ESP_LOGI(TAG, "new image marked valid");
    }
}

void tt_ota_register(httpd_handle_t server)
{
    const httpd_uri_t nonce = {.uri = "/ota/nonce", .method = HTTP_GET, .handler = nonce_get};
    const httpd_uri_t post = {.uri = "/ota", .method = HTTP_POST, .handler = ota_post};
    httpd_register_uri_handler(server, &nonce);
    httpd_register_uri_handler(server, &post);
}
