/*
 * The web UI's TLS key and certificate.
 *
 * The key (ECDSA P-256) is made here at first boot and kept in NVS; it never
 * leaves the device. The certificate comes from outside, on the HTTP port:
 *
 *   GET  /cert/csr  a CSR for CONFIG_TD_WEB_FQDN, signed with the key (PEM)
 *   POST /cert      the certificate and its chain (PEM, leaf first)
 *
 * A certificate is taken if it is for this key and name, chains to a CA in
 * the certificate bundle, is valid now, and lasts at least as long as the
 * one it replaces. That needs no password: all anyone can put here is what a
 * public CA issued for this device's own key. devicecerts on islandfox
 * (devicecert tinyden) gets the CSR signed by Let's Encrypt over DNS-01, so
 * the device needn't be reachable from outside.
 */
#include <string.h>
#include <time.h>

#include "esp_crt_bundle.h"
#include "esp_http_server.h"
#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "mbedtls/pk.h"
#include "mbedtls/x509_crt.h"
#include "mbedtls/x509_csr.h"
#include "nvs.h"
#include "psa/crypto.h"
#include "sdkconfig.h"

#include "tinyden.h"

static const char *TAG = "cert";

#define NVS_NAMESPACE "tinyden"
#define NVS_KEY "tls_key"
#define NVS_CHAIN "tls_chain"
#define KEY_PEM_MAX 512
#define CHAIN_MAX (16 * 1024)
#define CSR_MAX 1024
#define PUBKEY_DER_MAX 128

/* The bundle's verify callback (esp_crt_bundle.c): esp_crt_bundle_attach
 * hands it to TLS configs, but it isn't in the header. With it, a chain
 * whose top certificate was issued by a CA in the bundle verifies. */
int esp_crt_verify_callback(void *buf, mbedtls_x509_crt *crt, int depth, uint32_t *flags);

static SemaphoreHandle_t s_lock;
static mbedtls_pk_context s_pk;
static bool s_have_key;
static char *s_key_pem;   /* NUL-terminated */
static char *s_chain_pem; /* NUL-terminated, or NULL */
static int64_t s_expiry;

/* ---- Helpers --------------------------------------------------------------------------- */

static int64_t unix_time(const mbedtls_x509_time *t)
{
    /* days from civil (Howard Hinnant's algorithm) */
    int y = t->year - (t->mon <= 2);
    int era = (y >= 0 ? y : y - 399) / 400;
    unsigned yoe = (unsigned)(y - era * 400);
    unsigned doy = (153 * (t->mon + (t->mon > 2 ? -3 : 9)) + 2) / 5 + t->day - 1;
    unsigned doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    int64_t days = (int64_t)era * 146097 + doe - 719468;
    return days * 86400 + t->hour * 3600 + t->min * 60 + t->sec;
}

static bool same_key(mbedtls_pk_context *a, mbedtls_pk_context *b)
{
    uint8_t da[PUBKEY_DER_MAX], db[PUBKEY_DER_MAX];
    int la = mbedtls_pk_write_pubkey_der(a, da, sizeof(da));
    int lb = mbedtls_pk_write_pubkey_der(b, db, sizeof(db));
    /* written at the end of the buffers */
    return la > 0 && la == lb && memcmp(da + sizeof(da) - la, db + sizeof(db) - lb, la) == 0;
}

static esp_err_t nvs_load(const char *key, char **out, size_t max)
{
    nvs_handle_t nvs;
    esp_err_t err = nvs_open(NVS_NAMESPACE, NVS_READONLY, &nvs);
    if (err != ESP_OK) {
        return err;
    }
    size_t len = 0;
    err = nvs_get_blob(nvs, key, NULL, &len);
    if (err == ESP_OK && (len == 0 || len > max)) {
        err = ESP_ERR_INVALID_SIZE;
    }
    char *buf = err == ESP_OK ? malloc(len + 1) : NULL;
    if (err == ESP_OK && !buf) {
        err = ESP_ERR_NO_MEM;
    }
    if (err == ESP_OK && (err = nvs_get_blob(nvs, key, buf, &len)) == ESP_OK) {
        buf[len] = '\0';
        *out = buf;
    } else {
        free(buf);
    }
    nvs_close(nvs);
    return err;
}

static esp_err_t nvs_store(const char *key, const char *val)
{
    nvs_handle_t nvs;
    esp_err_t err = nvs_open(NVS_NAMESPACE, NVS_READWRITE, &nvs);
    if (err != ESP_OK) {
        return err;
    }
    err = nvs_set_blob(nvs, key, val, strlen(val));
    if (err == ESP_OK) {
        err = nvs_commit(nvs);
    }
    nvs_close(nvs);
    return err;
}

/* A new P-256 key, as PEM in a new buffer */
static char *make_key(void)
{
    psa_key_attributes_t attr = PSA_KEY_ATTRIBUTES_INIT;
    psa_set_key_type(&attr, PSA_KEY_TYPE_ECC_KEY_PAIR(PSA_ECC_FAMILY_SECP_R1));
    psa_set_key_bits(&attr, 256);
    psa_set_key_usage_flags(&attr, PSA_KEY_USAGE_EXPORT | PSA_KEY_USAGE_SIGN_HASH);
    psa_set_key_algorithm(&attr, PSA_ALG_ECDSA(PSA_ALG_SHA_256));
    mbedtls_svc_key_id_t id;
    if (psa_generate_key(&attr, &id) != PSA_SUCCESS) {
        return NULL;
    }
    mbedtls_pk_context pk;
    mbedtls_pk_init(&pk);
    char *pem = malloc(KEY_PEM_MAX);
    if (!pem || mbedtls_pk_copy_from_psa(id, &pk) != 0 ||
        mbedtls_pk_write_key_pem(&pk, (unsigned char *)pem, KEY_PEM_MAX) != 0) {
        free(pem);
        pem = NULL;
    }
    mbedtls_pk_free(&pk);
    psa_destroy_key(id);
    return pem;
}

/*
 * Checks a chain (PEM, leaf first) for our key and name, against the
 * bundle and the clock. Returns NULL and sets *expiry, or the reason.
 */
static const char *check_chain(const char *pem, size_t len, int64_t *expiry)
{
    mbedtls_x509_crt chain;
    mbedtls_x509_crt_init(&chain);
    const char *why = NULL;
    uint32_t flags = 0;
    if (mbedtls_x509_crt_parse(&chain, (const unsigned char *)pem, len + 1) != 0) {
        why = "not a PEM certificate chain";
    } else if (!same_key(&chain.pk, &s_pk)) {
        why = "not for this device's key";
    } else if (esp_crt_bundle_attach(NULL) != ESP_OK) {
        why = "no certificate bundle";
    } else if (mbedtls_x509_crt_verify(&chain, NULL, NULL, CONFIG_TD_WEB_FQDN, &flags, esp_crt_verify_callback,
                                       NULL) != 0) {
        /* The bundle's callback aborts the verification (flags all set) when
         * no CA of the bundle signed the chain's top */
        static char buf[160];
        if (flags == UINT32_MAX) {
            snprintf(buf, sizeof(buf), "not signed by a CA of the certificate bundle");
        } else {
            snprintf(buf, sizeof(buf), "doesn't verify for %s (flags 0x%lx)", CONFIG_TD_WEB_FQDN,
                     (unsigned long)flags);
        }
        why = buf;
    } else {
        *expiry = unix_time(&chain.valid_to);
    }
    mbedtls_x509_crt_free(&chain);
    return why;
}

/* ---- HTTP ------------------------------------------------------------------------------ */

static esp_err_t csr_get(httpd_req_t *req)
{
    if (!s_have_key) {
        httpd_resp_send_err(req, HTTPD_500_INTERNAL_SERVER_ERROR, "no key");
        return ESP_FAIL;
    }
    mbedtls_x509write_csr csr;
    mbedtls_x509write_csr_init(&csr);
    char subject[96];
    snprintf(subject, sizeof(subject), "CN=%s", CONFIG_TD_WEB_FQDN);
    mbedtls_x509_san_list san = {.node = {.type = MBEDTLS_X509_SAN_DNS_NAME}};
    san.node.san.unstructured_name.p = (unsigned char *)CONFIG_TD_WEB_FQDN;
    san.node.san.unstructured_name.len = strlen(CONFIG_TD_WEB_FQDN);
    char *pem = malloc(CSR_MAX);
    xSemaphoreTake(s_lock, portMAX_DELAY);
    mbedtls_x509write_csr_set_key(&csr, &s_pk);
    mbedtls_x509write_csr_set_md_alg(&csr, MBEDTLS_MD_SHA256);
    int r = -1;
    if (pem && mbedtls_x509write_csr_set_subject_name(&csr, subject) == 0 &&
        mbedtls_x509write_csr_set_subject_alternative_name(&csr, &san) == 0) {
        r = mbedtls_x509write_csr_pem(&csr, (unsigned char *)pem, CSR_MAX);
    }
    xSemaphoreGive(s_lock);
    mbedtls_x509write_csr_free(&csr);
    if (r != 0) {
        ESP_LOGE(TAG, "making a CSR failed (%d)", r);
        free(pem);
        httpd_resp_send_err(req, HTTPD_500_INTERNAL_SERVER_ERROR, "CSR failed");
        return ESP_FAIL;
    }
    httpd_resp_set_type(req, "application/pkcs10");
    esp_err_t err = httpd_resp_sendstr(req, pem);
    free(pem);
    return err;
}

static esp_err_t reply(httpd_req_t *req, const char *status, const char *msg)
{
    httpd_resp_set_status(req, status);
    httpd_resp_set_type(req, "text/plain");
    return httpd_resp_sendstr(req, msg);
}

static esp_err_t cert_post(httpd_req_t *req)
{
    if (req->content_len == 0 || req->content_len > CHAIN_MAX) {
        return reply(req, "413 Content Too Large", "the chain must be 1 to 16384 bytes of PEM\n");
    }
    if (!td_clock_synced()) {
        return reply(req, "503 Service Unavailable", "the clock isn't set yet\n");
    }
    char *pem = malloc(req->content_len + 1);
    if (!pem) {
        return reply(req, "500 Internal Server Error", "no memory\n");
    }
    size_t got = 0;
    while (got < req->content_len) {
        int n = httpd_req_recv(req, pem + got, req->content_len - got);
        if (n == HTTPD_SOCK_ERR_TIMEOUT) {
            continue;
        }
        if (n <= 0) {
            free(pem);
            return ESP_FAIL;
        }
        got += n;
    }
    pem[got] = '\0';

    int64_t expiry = 0;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    const char *why = check_chain(pem, got, &expiry);
    if (!why && expiry < s_expiry) {
        why = "expires before the one in use";
    }
    if (!why && nvs_store(NVS_CHAIN, pem) != ESP_OK) {
        why = "can't store it";
    }
    bool changed = false;
    if (!why) {
        changed = !s_chain_pem || strcmp(s_chain_pem, pem) != 0;
        free(s_chain_pem);
        s_chain_pem = pem;
        pem = NULL;
        s_expiry = expiry;
    }
    xSemaphoreGive(s_lock);
    free(pem);
    if (why) {
        ESP_LOGW(TAG, "certificate refused: %s", why);
        char msg[200];
        snprintf(msg, sizeof(msg), "refused: %s\n", why);
        return reply(req, "422 Unprocessable Content", msg);
    }
    ESP_LOGI(TAG, "new certificate, valid until %lld", (long long)expiry);
    if (changed) {
        td_web_reload();
    }
    return reply(req, "200 OK", "ok\n");
}

void td_cert_register(httpd_handle_t server)
{
    static const httpd_uri_t csr = {.uri = "/cert/csr", .method = HTTP_GET, .handler = csr_get};
    static const httpd_uri_t post = {.uri = "/cert", .method = HTTP_POST, .handler = cert_post};
    httpd_register_uri_handler(server, &csr);
    httpd_register_uri_handler(server, &post);
}

/* ---- Startup --------------------------------------------------------------------------- */

void td_cert_init(void)
{
    s_lock = xSemaphoreCreateMutex();
    mbedtls_pk_init(&s_pk);
    if (nvs_load(NVS_KEY, &s_key_pem, KEY_PEM_MAX) != ESP_OK) {
        ESP_LOGI(TAG, "making a TLS key");
        s_key_pem = make_key();
        if (!s_key_pem || nvs_store(NVS_KEY, s_key_pem) != ESP_OK) {
            ESP_LOGE(TAG, "can't make or store a TLS key; no web UI");
            free(s_key_pem);
            s_key_pem = NULL;
            return;
        }
    }
    if (mbedtls_pk_parse_key(&s_pk, (const unsigned char *)s_key_pem, strlen(s_key_pem) + 1, NULL, 0) != 0) {
        ESP_LOGE(TAG, "stored TLS key unreadable; no web UI");
        return;
    }
    s_have_key = true;

    char *chain = NULL;
    if (nvs_load(NVS_CHAIN, &chain, CHAIN_MAX) != ESP_OK) {
        ESP_LOGW(TAG, "no certificate yet: GET /cert/csr, then POST /cert");
        return;
    }
    /* The clock isn't set yet at boot: only check that it's for our key. */
    mbedtls_x509_crt crt;
    mbedtls_x509_crt_init(&crt);
    if (mbedtls_x509_crt_parse(&crt, (const unsigned char *)chain, strlen(chain) + 1) == 0 &&
        same_key(&crt.pk, &s_pk)) {
        s_chain_pem = chain;
        s_expiry = unix_time(&crt.valid_to);
        ESP_LOGI(TAG, "certificate for %s, valid until %lld", CONFIG_TD_WEB_FQDN, (long long)s_expiry);
    } else {
        ESP_LOGW(TAG, "stored certificate isn't for this key; ignoring it");
        free(chain);
    }
    mbedtls_x509_crt_free(&crt);
}

bool td_cert_get(const char **key_pem, const char **chain_pem)
{
    if (!s_lock) {
        return false;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    bool ok = s_have_key && s_chain_pem;
    *key_pem = s_key_pem;
    *chain_pem = s_chain_pem;
    xSemaphoreGive(s_lock);
    return ok;
}

int64_t td_cert_expiry(void)
{
    return s_expiry;
}
