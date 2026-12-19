/*
 * The web UI on CONFIG_TD_WEB_PORT (HTTPS, with cert.c's certificate):
 * browse, download, upload, rename and delete files.
 *
 * Login is Kanidm's OAuth2 (authorization code with PKCE; tinyden is a
 * public client): /login sends the browser to Kanidm, which comes back to
 * /oauth/callback with a code, which kanidm.c trades for an ID token. Its
 * preferred_username is the user, who then needs to pass the same group
 * check as SFTP. A session is a random cookie, kept in RAM: a restart logs
 * everyone out.
 *
 * Files go through densftp's filesystem layer, so the web sees what SFTP
 * sees: with home directories, only /<user>.
 *
 *   GET  /                    the page (app.js, app.css)
 *   GET  /api/me              {"user", "version", "free", "total"}
 *   GET  /api/list?path=      {"path", "entries": [{"name", "dir", "size", "mtime"}]}
 *   GET  /api/file?path=      download (?inline=1 to view; Range works)
 *   PUT  /api/file?path=      upload, replacing (&mtime= sets its time)
 *   POST /api/mkdir?path=
 *   POST /api/delete?path=    a file or an empty directory
 *   POST /api/rename?from=&to=   refuses to replace
 *   POST /logout
 *
 * Every request but GET needs the header X-Tinyden: 1, which a cross-site
 * form can't send, and a same-origin Sec-Fetch-Site if the browser sends
 * one. Downloads and uploads run on worker tasks, so a big file doesn't hold
 * up the rest.
 */
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <stdarg.h>
#include <stdio.h>
#include <string.h>
#include <strings.h>
#include <sys/stat.h>

#include "esp_app_desc.h"
#include "esp_heap_caps.h"
#include "esp_https_server.h"
#include "esp_log.h"
#include "esp_random.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/idf_additions.h"
#include "freertos/queue.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "mbedtls/base64.h"
#include "psa/crypto.h"
#include "sdkconfig.h"

#include "densftp.h"
#include "myFilesystem.h"
#include "tinyden.h"

static const char *TAG = "web";

#define USER_MAX 64
#define TOKEN_LEN 43 /* 32 random bytes, base64url */
#define MAX_SESSIONS 16
#define MAX_PENDING 8
#define PENDING_TTL_US (10LL * 60 * 1000000)
#define SESSION_TTL_US ((int64_t)CONFIG_TD_WEB_SESSION_H * 3600 * 1000000)
#define PATH_MAX_LEN 1024
#define XFER_BUF (32 * 1024)
#define WORKERS 2
#define JOB_QUEUE 8
#define UPLOAD_PREFIX ".tdupload-"

extern const char index_html_start[] asm("_binary_index_html_start");
extern const char index_html_end[] asm("_binary_index_html_end");
extern const char app_js_start[] asm("_binary_app_js_start");
extern const char app_js_end[] asm("_binary_app_js_end");
extern const char app_css_start[] asm("_binary_app_css_start");
extern const char app_css_end[] asm("_binary_app_css_end");

typedef struct {
    char token[TOKEN_LEN + 1];
    char user[USER_MAX];
    int64_t expires_us;
} session_t;

typedef struct {
    char state[TOKEN_LEN + 1];
    char verifier[TOKEN_LEN + 1];
    char nonce[TOKEN_LEN + 1];
    int64_t expires_us;
} pending_t;

typedef struct {
    httpd_req_t *req;
    char user[USER_MAX];
    bool upload;
} job_t;

static SemaphoreHandle_t s_lock; /* sessions and pending logins */
static session_t s_sessions[MAX_SESSIONS];
static pending_t s_pending[MAX_PENDING];
static SemaphoreHandle_t s_server_lock;
static httpd_handle_t s_server;
static QueueHandle_t s_jobs;
static volatile int s_jobs_active;

/* ---- Small helpers --------------------------------------------------------------------- */

static void b64url(const uint8_t *in, size_t n, char *out)
{
    static const char a[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
    size_t o = 0;
    for (size_t i = 0; i < n; i += 3) {
        uint32_t v = (uint32_t)in[i] << 16 | (i + 1 < n ? (uint32_t)in[i + 1] << 8 : 0) | (i + 2 < n ? in[i + 2] : 0);
        out[o++] = a[v >> 18 & 63];
        out[o++] = a[v >> 12 & 63];
        if (i + 1 < n) out[o++] = a[v >> 6 & 63];
        if (i + 2 < n) out[o++] = a[v & 63];
    }
    out[o] = '\0';
}

static void random_token(char out[TOKEN_LEN + 1])
{
    uint8_t raw[32];
    esp_fill_random(raw, sizeof(raw));
    b64url(raw, sizeof(raw), out);
}

static bool equal_ct(const char *a, const char *b, size_t n)
{
    uint8_t d = 0;
    for (size_t i = 0; i < n; i++) d |= (uint8_t)a[i] ^ (uint8_t)b[i];
    return d == 0;
}

/* Percent-encodes all but RFC 3986's unreserved characters (and '/' if keep_slash). */
static void pct_encode(char *out, size_t cap, const char *s, bool keep_slash)
{
    static const char hex[] = "0123456789ABCDEF";
    size_t o = 0;
    for (; *s && o + 4 < cap; s++) {
        unsigned char c = (unsigned char)*s;
        if ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' ||
            c == '_' || c == '~' || (keep_slash && c == '/')) {
            out[o++] = (char)c;
        } else {
            out[o++] = '%';
            out[o++] = hex[c >> 4];
            out[o++] = hex[c & 15];
        }
    }
    out[o] = '\0';
}

static int hexval(char c)
{
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
}

/* Decodes %XX and '+' in place. False on a bad escape or a NUL. */
static bool url_decode(char *s)
{
    char *o = s;
    for (const char *p = s; *p; p++) {
        if (*p == '%') {
            int h = hexval(p[1]), l = h < 0 ? -1 : hexval(p[2]);
            if (l < 0 || (h == 0 && l == 0)) return false;
            *o++ = (char)(h << 4 | l);
            p += 2;
        } else {
            *o++ = *p == '+' ? ' ' : *p;
        }
    }
    *o = '\0';
    return true;
}

/* A query parameter, decoded, into out. */
static bool query_param(httpd_req_t *req, const char *key, char *out, size_t cap)
{
    size_t qlen = httpd_req_get_url_query_len(req);
    if (qlen == 0) return false;
    char *q = malloc(qlen + 1);
    bool ok = q && httpd_req_get_url_query_str(req, q, qlen + 1) == ESP_OK &&
              httpd_query_key_value(q, key, out, cap) == ESP_OK && url_decode(out);
    free(q);
    return ok;
}

/* Growable text in PSRAM */
typedef struct {
    char *p;
    size_t len, cap;
    bool oom;
} sbuf_t;

static void sb_add(sbuf_t *b, const char *s, size_t n)
{
    if (b->oom) return;
    if (b->len + n + 1 > b->cap) {
        size_t cap = (b->len + n + 1) * 2;
        char *p = heap_caps_realloc(b->p, cap, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
        if (!p) {
            b->oom = true;
            return;
        }
        b->p = p;
        b->cap = cap;
    }
    memcpy(b->p + b->len, s, n);
    b->len += n;
    b->p[b->len] = '\0';
}

static void sb_str(sbuf_t *b, const char *s)
{
    sb_add(b, s, strlen(s));
}

static void __attribute__((format(printf, 2, 3))) sb_printf(sbuf_t *b, const char *fmt, ...)
{
    char tmp[160];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(tmp, sizeof(tmp), fmt, ap);
    va_end(ap);
    if (n > 0) sb_add(b, tmp, (size_t)n < sizeof(tmp) ? (size_t)n : sizeof(tmp) - 1);
}

/* A JSON string (quoted) */
static void sb_json(sbuf_t *b, const char *s)
{
    sb_str(b, "\"");
    for (; *s; s++) {
        unsigned char c = (unsigned char)*s;
        if (c == '"' || c == '\\') {
            char e[2] = {'\\', (char)c};
            sb_add(b, e, 2);
        } else if (c < 0x20) {
            sb_printf(b, "\\u%04x", c);
        } else {
            sb_add(b, (const char *)&c, 1);
        }
    }
    sb_str(b, "\"");
}

/* ---- Responses --------------------------------------------------------------------------- */

static void common_headers(httpd_req_t *req)
{
    httpd_resp_set_hdr(req, "X-Content-Type-Options", "nosniff");
    httpd_resp_set_hdr(req, "Referrer-Policy", "no-referrer");
    httpd_resp_set_hdr(req, "Strict-Transport-Security", "max-age=31536000");
    httpd_resp_set_hdr(req, "Cache-Control", "no-store");
}

static esp_err_t send_json(httpd_req_t *req, const char *status, sbuf_t *b)
{
    common_headers(req);
    httpd_resp_set_status(req, status);
    httpd_resp_set_type(req, "application/json");
    esp_err_t err = b->oom ? httpd_resp_send_500(req) : httpd_resp_send(req, b->p ? b->p : "{}", b->len ? b->len : 2);
    heap_caps_free(b->p);
    return err;
}

static esp_err_t send_error(httpd_req_t *req, const char *status, const char *msg)
{
    sbuf_t b = {0};
    sb_str(&b, "{\"error\":");
    sb_json(&b, msg);
    sb_str(&b, "}");
    return send_json(req, status, &b);
}

/* An errno from the dsf_* calls */
static esp_err_t send_errno(httpd_req_t *req, int e)
{
    switch (e) {
    case ENOENT: return send_error(req, "404 Not Found", "no such file or directory");
    case ENOTDIR: return send_error(req, "404 Not Found", "not a directory");
    case EEXIST: return send_error(req, "409 Conflict", "already exists");
    case ENOTEMPTY: return send_error(req, "409 Conflict", "directory not empty");
    case EISDIR: return send_error(req, "409 Conflict", "is a directory");
    case EROFS: return send_error(req, "403 Forbidden", "read-only: a mirror member is missing");
    case EACCES:
    case EPERM: return send_error(req, "403 Forbidden", "not allowed");
    case ENOSPC: return send_error(req, "507 Insufficient Storage", "no space left");
    case ENAMETOOLONG: return send_error(req, "400 Bad Request", "name too long");
    case EINVAL: return send_error(req, "400 Bad Request", "invalid name");
    case EIO: return send_error(req, "503 Service Unavailable", "storage unavailable");
    default: {
        char msg[48];
        snprintf(msg, sizeof(msg), "failed (errno %d)", e);
        return send_error(req, "500 Internal Server Error", msg);
    }
    }
}

static esp_err_t redirect(httpd_req_t *req, const char *to)
{
    common_headers(req);
    httpd_resp_set_status(req, "302 Found");
    httpd_resp_set_hdr(req, "Location", to);
    return httpd_resp_send(req, NULL, 0);
}

/* A short page for login errors, in the UI's style */
static esp_err_t message_page(httpd_req_t *req, const char *status, const char *msg)
{
    static const char head[] = "<!DOCTYPE html><html lang=\"en\"><head><meta charset=\"UTF-8\">"
                               "<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">"
                               "<title>tinyden</title><link rel=\"stylesheet\" href=\"/app.css\"></head>"
                               "<body><div class=\"header\"><h1>tinyden</h1><p>";
    static const char tail[] = "</p><p><a href=\"/login\">Log in again</a></p></div></body></html>";
    sbuf_t b = {0};
    sb_str(&b, head);
    sb_str(&b, msg); /* fixed text, no markup to escape */
    sb_str(&b, tail);
    common_headers(req);
    httpd_resp_set_hdr(req, "Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src data:");
    httpd_resp_set_status(req, status);
    httpd_resp_set_type(req, "text/html; charset=utf-8");
    esp_err_t err = b.oom ? httpd_resp_send_500(req) : httpd_resp_send(req, b.p, b.len);
    heap_caps_free(b.p);
    return err;
}

/* ---- Sessions ---------------------------------------------------------------------------- */

/* The session's user, if the request has a live session cookie. */
static bool session_user(httpd_req_t *req, char user[USER_MAX])
{
    char tok[TOKEN_LEN + 2];
    size_t len = sizeof(tok);
    if (httpd_req_get_cookie_val(req, "td_session", tok, &len) != ESP_OK || strlen(tok) != TOKEN_LEN) {
        return false;
    }
    bool found = false;
    int64_t now = esp_timer_get_time();
    xSemaphoreTake(s_lock, portMAX_DELAY);
    for (int i = 0; i < MAX_SESSIONS; i++) {
        session_t *s = &s_sessions[i];
        if (s->token[0] && now < s->expires_us && equal_ct(s->token, tok, TOKEN_LEN)) {
            strcpy(user, s->user);
            found = true;
        }
    }
    xSemaphoreGive(s_lock);
    return found;
}

static void count_sessions_locked(void)
{
    int64_t now = esp_timer_get_time();
    uint32_t n = 0;
    for (int i = 0; i < MAX_SESSIONS; i++) {
        if (s_sessions[i].token[0] && now < s_sessions[i].expires_us) n++;
    }
    g_td.web_sessions = n;
}

static void new_session(const char *user, char token[TOKEN_LEN + 1])
{
    random_token(token);
    int64_t now = esp_timer_get_time();
    xSemaphoreTake(s_lock, portMAX_DELAY);
    /* A free or expired slot, or else the one that expires first */
    session_t *v = &s_sessions[0];
    for (int i = 0; i < MAX_SESSIONS; i++) {
        session_t *s = &s_sessions[i];
        if (!s->token[0] || now >= s->expires_us) {
            v = s;
            break;
        }
        if (s->expires_us < v->expires_us) v = s;
    }
    strcpy(v->token, token);
    strlcpy(v->user, user, sizeof(v->user));
    v->expires_us = now + SESSION_TTL_US;
    count_sessions_locked();
    xSemaphoreGive(s_lock);
}

static void end_session(httpd_req_t *req)
{
    char tok[TOKEN_LEN + 2];
    size_t len = sizeof(tok);
    if (httpd_req_get_cookie_val(req, "td_session", tok, &len) != ESP_OK || strlen(tok) != TOKEN_LEN) {
        return;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    for (int i = 0; i < MAX_SESSIONS; i++) {
        if (s_sessions[i].token[0] && equal_ct(s_sessions[i].token, tok, TOKEN_LEN)) {
            memset(&s_sessions[i], 0, sizeof(s_sessions[i]));
        }
    }
    count_sessions_locked();
    xSemaphoreGive(s_lock);
}

/* Not a GET: must come from our own page (CSRF) */
static bool same_origin(httpd_req_t *req)
{
    if (httpd_req_get_hdr_value_len(req, "X-Tinyden") == 0) {
        return false;
    }
    char site[24];
    if (httpd_req_get_hdr_value_str(req, "Sec-Fetch-Site", site, sizeof(site)) == ESP_OK) {
        return strcmp(site, "same-origin") == 0;
    }
    return true;
}

/* The user for an API request, or false after answering it. */
static bool api_user(httpd_req_t *req, char user[USER_MAX])
{
    if (req->method != HTTP_GET && !same_origin(req)) {
        send_error(req, "403 Forbidden", "cross-site request");
        return false;
    }
    if (!session_user(req, user)) {
        send_error(req, "401 Unauthorized", "not logged in");
        return false;
    }
    return true;
}

/* ---- Login -------------------------------------------------------------------------------- */

static void redirect_uri(char *out, size_t cap)
{
    if (CONFIG_TD_WEB_PORT == 443) {
        snprintf(out, cap, "https://%s/oauth/callback", CONFIG_TD_WEB_FQDN);
    } else {
        snprintf(out, cap, "https://%s:%d/oauth/callback", CONFIG_TD_WEB_FQDN, CONFIG_TD_WEB_PORT);
    }
}

static esp_err_t login_get(httpd_req_t *req)
{
    pending_t p;
    random_token(p.state);
    random_token(p.verifier);
    random_token(p.nonce);
    p.expires_us = esp_timer_get_time() + PENDING_TTL_US;
    uint8_t digest[32];
    size_t dlen;
    if (psa_hash_compute(PSA_ALG_SHA_256, (const uint8_t *)p.verifier, TOKEN_LEN, digest, sizeof(digest), &dlen) !=
        PSA_SUCCESS) {
        return httpd_resp_send_500(req);
    }
    char challenge[TOKEN_LEN + 1];
    b64url(digest, sizeof(digest), challenge);

    xSemaphoreTake(s_lock, portMAX_DELAY);
    pending_t *v = &s_pending[0];
    for (int i = 0; i < MAX_PENDING; i++) {
        if (s_pending[i].expires_us < v->expires_us) v = &s_pending[i];
    }
    *v = p;
    xSemaphoreGive(s_lock);

    char cb[128], cb_enc[192];
    redirect_uri(cb, sizeof(cb));
    pct_encode(cb_enc, sizeof(cb_enc), cb, false);
    static char url[768];
    snprintf(url, sizeof(url),
             "%s/ui/oauth2?response_type=code&client_id=%s&redirect_uri=%s&scope=openid%%20profile"
             "&state=%s&nonce=%s&code_challenge=%s&code_challenge_method=S256",
             CONFIG_TD_KANIDM_URL, CONFIG_TD_WEB_OAUTH_CLIENT, cb_enc, p.state, p.nonce, challenge);
    /* Ties the login to this browser: the callback must come with it */
    static char cookie[128];
    snprintf(cookie, sizeof(cookie), "td_login=%s; Path=/oauth; Max-Age=600; Secure; HttpOnly; SameSite=Lax",
             p.state);
    httpd_resp_set_hdr(req, "Set-Cookie", cookie);
    return redirect(req, url);
}

static esp_err_t callback_get(httpd_req_t *req)
{
    char err[64];
    if (query_param(req, "error", err, sizeof(err))) {
        g_td.web_logins_refused++;
        return message_page(req, "403 Forbidden", "Kanidm didn't log you in.");
    }
    /* Kanidm's codes are encrypted tokens (JWE), of no fixed length: as long
     * as the whole query at most */
    size_t code_cap = httpd_req_get_url_query_len(req) + 1;
    char state[TOKEN_LEN + 2], cookie[TOKEN_LEN + 2], *code = malloc(code_cap);
    size_t clen = sizeof(cookie);
    if (!code || !query_param(req, "code", code, code_cap) || !query_param(req, "state", state, sizeof(state)) ||
        httpd_req_get_cookie_val(req, "td_login", cookie, &clen) != ESP_OK || strlen(state) != TOKEN_LEN ||
        strcmp(state, cookie) != 0) {
        free(code);
        return message_page(req, "400 Bad Request", "That login link is broken or from another browser.");
    }
    pending_t p = {0};
    int64_t now = esp_timer_get_time();
    xSemaphoreTake(s_lock, portMAX_DELAY);
    for (int i = 0; i < MAX_PENDING; i++) {
        if (now < s_pending[i].expires_us && equal_ct(s_pending[i].state, state, TOKEN_LEN)) {
            p = s_pending[i];
            memset(&s_pending[i], 0, sizeof(s_pending[i])); /* single use */
        }
    }
    xSemaphoreGive(s_lock);
    if (!p.state[0]) {
        free(code);
        return message_page(req, "400 Bad Request", "That login took too long.");
    }

    char cb[128], user[USER_MAX];
    redirect_uri(cb, sizeof(cb));
    bool ok = td_kanidm_oauth_login(code, p.verifier, cb, p.nonce, user, sizeof(user));
    free(code);
    if (!ok) {
        g_td.web_logins_refused++;
        return message_page(req, "502 Bad Gateway", "Kanidm's answer didn't check out.");
    }
    if (!densftp_valid_user(user) || !td_kanidm_allowed(user)) {
        g_td.web_logins_refused++;
        ESP_LOGW(TAG, "%s may not log in", user);
        return message_page(req, "403 Forbidden", "You may not use tinyden.");
    }
    char token[TOKEN_LEN + 1];
    new_session(user, token);
    g_td.web_logins_total++;
    ESP_LOGI(TAG, "%s logged in", user);
    static char set[160];
    snprintf(set, sizeof(set), "td_session=%s; Path=/; Max-Age=%d; Secure; HttpOnly; SameSite=Lax", token,
             CONFIG_TD_WEB_SESSION_H * 3600);
    httpd_resp_set_hdr(req, "Set-Cookie", set);
    return redirect(req, "/");
}

static esp_err_t logout_post(httpd_req_t *req)
{
    if (!same_origin(req)) {
        return send_error(req, "403 Forbidden", "cross-site request");
    }
    end_session(req);
    httpd_resp_set_hdr(req, "Set-Cookie", "td_session=; Path=/; Max-Age=0; Secure; HttpOnly; SameSite=Lax");
    sbuf_t b = {0};
    sb_str(&b, "{}");
    return send_json(req, "200 OK", &b);
}

/* ---- Static files -------------------------------------------------------------------------- */

static esp_err_t send_asset(httpd_req_t *req, const char *type, const char *start, const char *end)
{
    common_headers(req);
    httpd_resp_set_hdr(req, "Content-Security-Policy",
                       "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; "
                       "connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'");
    httpd_resp_set_type(req, type);
    return httpd_resp_send(req, start, end - start - 1); /* embedded as TEXT: NUL-terminated */
}

static esp_err_t index_get(httpd_req_t *req)
{
    char user[USER_MAX];
    if (!session_user(req, user)) {
        return redirect(req, "/login");
    }
    return send_asset(req, "text/html; charset=utf-8", index_html_start, index_html_end);
}

static esp_err_t js_get(httpd_req_t *req)
{
    return send_asset(req, "text/javascript", app_js_start, app_js_end);
}

static esp_err_t css_get(httpd_req_t *req)
{
    return send_asset(req, "text/css", app_css_start, app_css_end);
}

/* ---- API ------------------------------------------------------------------------------------ */

static esp_err_t me_get(httpd_req_t *req)
{
    char user[USER_MAX];
    if (!api_user(req, user)) {
        return ESP_OK;
    }
    denfs_fsinfo st = {0};
    denfs *fs = td_storage_lock(NULL);
    bool have = fs && denfs_statfs(fs, &st) == 0;
    td_storage_unlock();
    sbuf_t b = {0};
    sb_str(&b, "{\"user\":");
    sb_json(&b, user);
    sb_str(&b, ",\"version\":");
    sb_json(&b, esp_app_get_description()->version);
    if (have) {
        sb_printf(&b, ",\"free\":%" PRIu64 ",\"total\":%" PRIu64, st.avail_blocks * st.block_size,
                  st.total_blocks * st.block_size);
    }
    sb_str(&b, "}");
    return send_json(req, "200 OK", &b);
}

/* The path parameter `key`, absolute, into path */
static bool path_param(httpd_req_t *req, const char *key, char *path)
{
    if (!query_param(req, key, path, PATH_MAX_LEN) || path[0] != '/') {
        send_error(req, "400 Bad Request", "missing or relative path");
        return false;
    }
    return true;
}

static esp_err_t list_get(httpd_req_t *req)
{
    char user[USER_MAX];
    if (!api_user(req, user)) {
        return ESP_OK;
    }
    char *path = malloc(PATH_MAX_LEN), *child = malloc(PATH_MAX_LEN + DENFS_NAME_MAX + 2);
    densftp_fs *fs = NULL;
    esp_err_t ret;
    dsf_dir_t d = NULL;
    if (!path || !child) {
        ret = httpd_resp_send_500(req);
    } else if (!path_param(req, "path", path)) {
        ret = ESP_OK;
    } else if (!(fs = densftp_fs_open(user))) {
        ret = send_errno(req, EIO);
    } else if (dsf_opendir(fs, &d, path) != 0) {
        ret = send_errno(req, errno);
    } else {
        sbuf_t b = {0};
        sb_str(&b, "{\"path\":");
        sb_json(&b, path);
        sb_str(&b, ",\"entries\":[");
        bool first = true;
        size_t plen = strlen(path);
        struct dirent *e;
        while ((e = dsf_readdir(fs, d))) {
            if (!strcmp(e->d_name, ".") || !strcmp(e->d_name, "..") ||
                !strncmp(e->d_name, UPLOAD_PREFIX, strlen(UPLOAD_PREFIX))) {
                continue;
            }
            snprintf(child, PATH_MAX_LEN + DENFS_NAME_MAX + 2, "%s%s%s", path, path[plen - 1] == '/' ? "" : "/",
                     e->d_name);
            struct stat st;
            if (dsf_stat(fs, child, &st) != 0) {
                continue; /* gone meanwhile */
            }
            sb_str(&b, first ? "{\"name\":" : ",{\"name\":");
            first = false;
            sb_json(&b, e->d_name);
            sb_printf(&b, ",\"dir\":%s,\"size\":%lld,\"mtime\":%lld}", S_ISDIR(st.st_mode) ? "true" : "false",
                      (long long)st.st_size, (long long)st.st_mtime);
        }
        dsf_closedir(fs, d);
        sb_str(&b, "]}");
        ret = send_json(req, "200 OK", &b);
    }
    densftp_fs_close(fs);
    free(path);
    free(child);
    return ret;
}

static esp_err_t mkdir_post(httpd_req_t *req)
{
    char user[USER_MAX], path[PATH_MAX_LEN];
    if (!api_user(req, user) || !path_param(req, "path", path)) {
        return ESP_OK;
    }
    densftp_fs *fs = densftp_fs_open(user);
    int e = !fs ? EIO : dsf_mkdir(fs, path, 0755) != 0 ? errno : 0;
    densftp_fs_close(fs);
    if (e) {
        return send_errno(req, e);
    }
    sbuf_t b = {0};
    sb_str(&b, "{}");
    return send_json(req, "200 OK", &b);
}

static esp_err_t delete_post(httpd_req_t *req)
{
    char user[USER_MAX], path[PATH_MAX_LEN];
    if (!api_user(req, user) || !path_param(req, "path", path)) {
        return ESP_OK;
    }
    densftp_fs *fs = densftp_fs_open(user);
    struct stat st;
    int e = !fs                              ? EIO
            : dsf_stat(fs, path, &st) != 0   ? errno
            : S_ISDIR(st.st_mode)            ? (dsf_rmdir(fs, path) != 0 ? errno : 0)
            : dsf_remove(fs, path) != 0      ? errno
                                             : 0;
    densftp_fs_close(fs);
    if (e) {
        return send_errno(req, e);
    }
    sbuf_t b = {0};
    sb_str(&b, "{}");
    return send_json(req, "200 OK", &b);
}

static esp_err_t rename_post(httpd_req_t *req)
{
    char user[USER_MAX], from[PATH_MAX_LEN], to[PATH_MAX_LEN];
    if (!api_user(req, user) || !path_param(req, "from", from) || !path_param(req, "to", to)) {
        return ESP_OK;
    }
    densftp_fs *fs = densftp_fs_open(user);
    struct stat st;
    int e = !fs                                  ? EIO
            : dsf_stat(fs, to, &st) == 0         ? EEXIST
            : dsf_rename(fs, from, to) != 0      ? errno
                                                 : 0;
    densftp_fs_close(fs);
    if (e) {
        return send_errno(req, e);
    }
    sbuf_t b = {0};
    sb_str(&b, "{}");
    return send_json(req, "200 OK", &b);
}

/* ---- Transfers (on the workers) ---------------------------------------------------------- */

static bool send_all(httpd_req_t *req, const char *buf, size_t len)
{
    int timeouts = 0;
    while (len) {
        int n = httpd_send(req, buf, len);
        if (n == HTTPD_SOCK_ERR_TIMEOUT && ++timeouts < 6) {
            continue;
        }
        if (n <= 0) {
            return false;
        }
        timeouts = 0;
        buf += n;
        len -= n;
    }
    return true;
}

typedef struct {
    const char *ext;
    const char *type;
} mime_t;

/* What ?inline=1 may show in the browser; anything else downloads. app.ts
 * has the same list (viewable), for its View buttons. */
static const mime_t s_inline[] = {
    {"txt", "text/plain; charset=utf-8"}, {"log", "text/plain; charset=utf-8"}, {"md", "text/plain; charset=utf-8"},
    {"pdf", "application/pdf"},           {"png", "image/png"},                 {"jpg", "image/jpeg"},
    {"jpeg", "image/jpeg"},               {"gif", "image/gif"},                 {"webp", "image/webp"},
    {"svg", "image/svg+xml"},             {"mp4", "video/mp4"},                 {"webm", "video/webm"},
    {"mp3", "audio/mpeg"},                {"ogg", "audio/ogg"},                 {"flac", "audio/flac"},
    {"wav", "audio/wav"},
};

static const char *inline_type(const char *name)
{
    const char *dot = strrchr(name, '.');
    if (!dot) return NULL;
    for (size_t i = 0; i < sizeof(s_inline) / sizeof(s_inline[0]); i++) {
        if (strcasecmp(dot + 1, s_inline[i].ext) == 0) return s_inline[i].type;
    }
    return NULL;
}

/* "bytes=a-b", "bytes=a-" or "bytes=-n" against size. False: not one range we take. */
static bool parse_range(const char *h, uint64_t size, uint64_t *start, uint64_t *end)
{
    if (strncmp(h, "bytes=", 6) != 0 || strchr(h, ',') || size == 0) return false;
    const char *p = h + 6;
    char *e;
    if (*p == '-') {
        uint64_t n = strtoull(p + 1, &e, 10);
        if (*e || n == 0) return false;
        *start = n >= size ? 0 : size - n;
        *end = size - 1;
        return true;
    }
    *start = strtoull(p, &e, 10);
    if (*e != '-' || *start >= size) return false;
    if (e[1]) {
        char *e2;
        *end = strtoull(e + 1, &e2, 10);
        if (*e2 || *end < *start) return false;
        if (*end >= size) *end = size - 1;
    } else {
        *end = size - 1;
    }
    return true;
}

static void download(httpd_req_t *req, const char *user)
{
    char *path = malloc(PATH_MAX_LEN);
    uint8_t *buf = heap_caps_malloc(XFER_BUF, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
    densftp_fs *fs = NULL;
    int fd = -1;
    struct stat st;
    if (!path || !buf) {
        httpd_resp_send_500(req);
        goto out;
    }
    if (!path_param(req, "path", path)) {
        goto out;
    }
    if (!(fs = densftp_fs_open(user))) {
        send_errno(req, EIO);
        goto out;
    }
    if (dsf_stat(fs, path, &st) != 0) {
        send_errno(req, errno);
        goto out;
    }
    if (S_ISDIR(st.st_mode)) {
        send_errno(req, EISDIR);
        goto out;
    }
    if ((fd = dsf_open(fs, path, O_RDONLY, 0)) < 0) {
        send_errno(req, errno);
        goto out;
    }
    const char *name = strrchr(path, '/') + 1;
    char flag[4];
    const char *type = query_param(req, "inline", flag, sizeof(flag)) ? inline_type(name) : NULL;
    uint64_t size = (uint64_t)st.st_size, start = 0, end = size ? size - 1 : 0;
    bool partial = false;
    char range[64];
    if (httpd_req_get_hdr_value_str(req, "Range", range, sizeof(range)) == ESP_OK) {
        if (!parse_range(range, size, &start, &end)) {
            snprintf(range, sizeof(range), "bytes */%" PRIu64, size);
            httpd_resp_set_hdr(req, "Content-Range", range);
            send_error(req, "416 Range Not Satisfiable", "bad range");
            goto out;
        }
        partial = true;
    }
    uint64_t len = size ? end - start + 1 : 0;

    /* The head by hand: httpd_resp_* can't stream a body with a Content-Length */
    char enc[3 * DENFS_NAME_MAX + 1], *head = (char *)buf;
    pct_encode(enc, sizeof(enc), name, false);
    int n = snprintf(head, XFER_BUF,
                     "HTTP/1.1 %s\r\nContent-Type: %s\r\nContent-Length: %" PRIu64 "\r\n"
                     "Content-Disposition: %s; filename*=UTF-8''%s\r\nAccept-Ranges: bytes\r\n"
                     "X-Content-Type-Options: nosniff\r\nCache-Control: private, no-cache\r\n"
                     "Content-Security-Policy: %s\r\nReferrer-Policy: no-referrer\r\n",
                     partial ? "206 Partial Content" : "200 OK", type ? type : "application/octet-stream", len,
                     type ? "inline" : "attachment", enc,
                     /* Files are the users', not ours: no scripts on this origin. A PDF viewer can't run sandboxed. */
                     type && !strcmp(type, "application/pdf") ? "default-src 'none'; object-src 'self'"
                                                              : "sandbox; default-src 'none'; img-src 'self'; "
                                                                "media-src 'self'; style-src 'unsafe-inline'");
    if (partial) {
        n += snprintf(head + n, XFER_BUF - n, "Content-Range: bytes %" PRIu64 "-%" PRIu64 "/%" PRIu64 "\r\n", start,
                      end, size);
    }
    n += snprintf(head + n, XFER_BUF - n, "\r\n");
    if (!send_all(req, head, n)) {
        goto out;
    }
    uint64_t off = start;
    while (len) {
        unsigned want = len < XFER_BUF ? (unsigned)len : XFER_BUF;
        unsigned o[2] = {(unsigned)(off & 0xFFFFFFFF), (unsigned)(off >> 32)};
        int got = dsf_pread(fs, fd, buf, want, o);
        if (got <= 0 || !send_all(req, (const char *)buf, got)) {
            /* Too late for an error status: cut the connection short */
            ESP_LOGW(TAG, "%s: download of %s broke off at %" PRIu64, user, path, off);
            httpd_sess_trigger_close(req->handle, httpd_req_to_sockfd(req));
            break;
        }
        off += got;
        len -= got;
    }
out:
    if (fd >= 0) dsf_close(fs, fd);
    densftp_fs_close(fs);
    heap_caps_free(buf);
    free(path);
}

static void upload(httpd_req_t *req, const char *user)
{
    char *path = malloc(PATH_MAX_LEN), *tmp = malloc(PATH_MAX_LEN + 32);
    uint8_t *buf = heap_caps_malloc(XFER_BUF, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
    densftp_fs *fs = NULL;
    int fd = -1;
    bool made_tmp = false;
    if (!path || !tmp || !buf) {
        httpd_resp_send_500(req);
        goto out;
    }
    if (!path_param(req, "path", path)) {
        goto out;
    }
    char *slash = strrchr(path, '/');
    if (!slash[1] || strlen(slash + 1) > DENFS_NAME_MAX) {
        send_errno(req, EINVAL);
        goto out;
    }
    if (!(fs = densftp_fs_open(user))) {
        send_errno(req, EIO);
        goto out;
    }
    struct stat st;
    if (dsf_stat(fs, path, &st) == 0 && S_ISDIR(st.st_mode)) {
        send_errno(req, EISDIR);
        goto out;
    }
    /* Into a temporary file beside it, then renamed over it: an upload that
     * breaks off leaves the old file alone. */
    char rnd[TOKEN_LEN + 1];
    random_token(rnd);
    snprintf(tmp, PATH_MAX_LEN + 32, "%.*s/" UPLOAD_PREFIX "%.12s", (int)(slash - path), path, rnd);
    if ((fd = dsf_open(fs, tmp, O_WRONLY | O_CREAT | O_TRUNC, 0644)) < 0) {
        send_errno(req, errno);
        goto out;
    }
    made_tmp = true;
    size_t left = req->content_len;
    uint64_t off = 0;
    int timeouts = 0;
    while (left) {
        int n = httpd_req_recv(req, (char *)buf, left < XFER_BUF ? left : XFER_BUF);
        if (n == HTTPD_SOCK_ERR_TIMEOUT && ++timeouts < 6) {
            continue;
        }
        if (n <= 0) {
            ESP_LOGW(TAG, "%s: upload of %s broke off at %" PRIu64, user, path, off);
            goto out; /* the connection is gone: no answer */
        }
        timeouts = 0;
        for (int done = 0; done < n;) {
            unsigned o[2] = {(unsigned)(off & 0xFFFFFFFF), (unsigned)(off >> 32)};
            int w = dsf_pwrite(fs, fd, buf + done, n - done, o);
            if (w <= 0) {
                send_errno(req, w < 0 ? errno : EIO);
                goto out;
            }
            done += w;
            off += w;
        }
        left -= n;
    }
    int r = dsf_close(fs, fd); /* commits: on both sticks once we answer */
    fd = -1;
    if (r != 0 || dsf_rename(fs, tmp, path) != 0) {
        send_errno(req, errno);
        goto out;
    }
    made_tmp = false;
    char mtime[24];
    if (query_param(req, "mtime", mtime, sizeof(mtime))) {
        uint32_t t = (uint32_t)strtoul(mtime, NULL, 10);
        dsf_settime(fs, path, t, t);
    }
    sbuf_t b = {0};
    sb_printf(&b, "{\"size\":%" PRIu64 "}", off);
    send_json(req, "200 OK", &b);
out:
    if (fd >= 0) dsf_close(fs, fd);
    if (made_tmp) dsf_remove(fs, tmp);
    densftp_fs_close(fs);
    heap_caps_free(buf);
    free(path);
    free(tmp);
}

static void worker(void *arg)
{
    for (;;) {
        job_t j;
        xQueueReceive(s_jobs, &j, portMAX_DELAY);
        if (j.upload) {
            upload(j.req, j.user);
        } else {
            download(j.req, j.user);
        }
        httpd_req_async_handler_complete(j.req);
        __atomic_fetch_sub(&s_jobs_active, 1, __ATOMIC_RELAXED);
    }
}

static esp_err_t file_handler(httpd_req_t *req)
{
    job_t j = {.upload = req->method == HTTP_PUT};
    if (!api_user(req, j.user)) {
        return ESP_OK;
    }
    if (httpd_req_async_handler_begin(req, &j.req) != ESP_OK) {
        return send_error(req, "503 Service Unavailable", "busy");
    }
    __atomic_fetch_add(&s_jobs_active, 1, __ATOMIC_RELAXED);
    if (xQueueSend(s_jobs, &j, 0) != pdTRUE) {
        send_error(j.req, "503 Service Unavailable", "too many transfers");
        httpd_req_async_handler_complete(j.req);
        __atomic_fetch_sub(&s_jobs_active, 1, __ATOMIC_RELAXED);
    }
    return ESP_OK;
}

/* ---- Server ------------------------------------------------------------------------------- */

static const httpd_uri_t s_uris[] = {
    {.uri = "/", .method = HTTP_GET, .handler = index_get},
    {.uri = "/app.js", .method = HTTP_GET, .handler = js_get},
    {.uri = "/app.css", .method = HTTP_GET, .handler = css_get},
    {.uri = "/login", .method = HTTP_GET, .handler = login_get},
    {.uri = "/oauth/callback", .method = HTTP_GET, .handler = callback_get},
    {.uri = "/logout", .method = HTTP_POST, .handler = logout_post},
    {.uri = "/api/me", .method = HTTP_GET, .handler = me_get},
    {.uri = "/api/list", .method = HTTP_GET, .handler = list_get},
    {.uri = "/api/file", .method = HTTP_GET, .handler = file_handler},
    {.uri = "/api/file", .method = HTTP_PUT, .handler = file_handler},
    {.uri = "/api/mkdir", .method = HTTP_POST, .handler = mkdir_post},
    {.uri = "/api/delete", .method = HTTP_POST, .handler = delete_post},
    {.uri = "/api/rename", .method = HTTP_POST, .handler = rename_post},
};

/* GET / on port 80: on to the web UI */
static esp_err_t http_root_get(httpd_req_t *req)
{
    const char *key, *chain;
    if (!td_cert_get(&key, &chain)) {
        httpd_resp_set_status(req, "503 Service Unavailable");
        httpd_resp_set_type(req, "text/plain");
        return httpd_resp_sendstr(req, "The web UI has no certificate yet (devicecerts on islandfox brings it).\n");
    }
    char url[96];
    if (CONFIG_TD_WEB_PORT == 443) {
        snprintf(url, sizeof(url), "https://%s/", CONFIG_TD_WEB_FQDN);
    } else {
        snprintf(url, sizeof(url), "https://%s:%d/", CONFIG_TD_WEB_FQDN, CONFIG_TD_WEB_PORT);
    }
    return redirect(req, url);
}

void td_web_register_http(httpd_handle_t server)
{
    static const httpd_uri_t root = {.uri = "/", .method = HTTP_GET, .handler = http_root_get};
    httpd_register_uri_handler(server, &root);
}

void td_web_reload(void)
{
    if (!s_server_lock) {
        return;
    }
    xSemaphoreTake(s_server_lock, portMAX_DELAY);
    if (s_server) {
        /* Transfers hold requests of this server: let them finish first */
        for (int i = 0; i < 600 && s_jobs_active; i++) {
            vTaskDelay(pdMS_TO_TICKS(100));
        }
        httpd_ssl_stop(s_server);
        s_server = NULL;
    }
    const char *key, *chain;
    if (!td_cert_get(&key, &chain)) {
        ESP_LOGW(TAG, "no certificate yet; web UI off");
        xSemaphoreGive(s_server_lock);
        return;
    }
    httpd_ssl_config_t cfg = HTTPD_SSL_CONFIG_DEFAULT();
    cfg.servercert = (const uint8_t *)chain;
    cfg.servercert_len = strlen(chain) + 1;
    cfg.prvtkey_pem = (const uint8_t *)key;
    cfg.prvtkey_len = strlen(key) + 1;
    cfg.port_secure = CONFIG_TD_WEB_PORT;
    /* A TLS handshake needs a big stack; it never writes flash, so PSRAM */
    cfg.httpd.stack_size = 12288;
    cfg.httpd.task_caps = MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT;
    cfg.httpd.max_uri_handlers = sizeof(s_uris) / sizeof(s_uris[0]);
    cfg.httpd.max_resp_headers = 12;
    cfg.httpd.max_open_sockets = CONFIG_TD_WEB_MAX_CONNECTIONS;
    cfg.httpd.lru_purge_enable = true;
    cfg.httpd.recv_wait_timeout = 10;
    cfg.httpd.send_wait_timeout = 10;
    esp_err_t err = httpd_ssl_start(&s_server, &cfg);
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "HTTPS server failed to start: %s", esp_err_to_name(err));
        s_server = NULL;
    } else {
        for (size_t i = 0; i < sizeof(s_uris) / sizeof(s_uris[0]); i++) {
            httpd_register_uri_handler(s_server, &s_uris[i]);
        }
        ESP_LOGI(TAG, "web UI on https://%s:%d/", CONFIG_TD_WEB_FQDN, CONFIG_TD_WEB_PORT);
    }
    xSemaphoreGive(s_server_lock);
}

void td_web_start(void)
{
    s_lock = xSemaphoreCreateMutex();
    s_server_lock = xSemaphoreCreateMutex();
    s_jobs = xQueueCreate(JOB_QUEUE, sizeof(job_t));
    for (int i = 0; i < WORKERS; i++) {
        /* Stacks in PSRAM: they never write flash */
        xTaskCreateWithCaps(worker, "web_xfer", 6144, NULL, 5, NULL, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
    }
    td_web_reload();
}
