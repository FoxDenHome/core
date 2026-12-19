/*
 * SSH public keys and group membership from Kanidm.
 *
 * A login is allowed when the offered key is one of the person's SSH keys
 * and, with CONFIG_TD_KANIDM_GROUP set, the person is in that group:
 *
 *   GET {url}/v1/person/{name}/_ssh_pubkeys     ["ssh-ed25519 AAAA... comment", ...]
 *   GET {url}/v1/person/{name}/_attr/memberof   ["group@domain", ...] (nested groups included)
 *
 * Requests carry a service account's API token (TD_KANIDM_TOKEN at build
 * time, see secrets.c) or, without one, an anonymous session, like
 * kanidm-unixd's: anonymous may read people's SSH keys and groups.
 *
 *   POST {url}/v1/auth  {"step":{"init":"anonymous"}}   X-KANIDM-AUTH-SESSION-ID back
 *                       {"step":{"begin":"anonymous"}}  with that header
 *                       {"step":{"cred":"anonymous"}}   {"state":{"success":"<token>"}}
 *
 * The session lasts a day; it is renewed after ANON_RENEW_S, or when Kanidm
 * answers 401. Kanidm answers an empty list, not an error, when the token
 * may not read the keys, so a token without access just denies everyone.
 * Any error denies the login.
 *
 * Answers are kept for CONFIG_TD_KANIDM_CACHE_S: one login asks several times
 * (a query per offered key, then the signed request).
 *
 * The web UI logs in with OAuth2 (web.c): tinyden is a public client, so the
 * code is traded for tokens with only the PKCE verifier:
 *
 *   POST {url}/oauth2/token  grant_type=authorization_code&code=...&code_verifier=...
 *                            {"id_token":"<JWT>", ...}
 *
 * The ID token comes straight from Kanidm over a verified TLS connection, so
 * its signature needn't be checked (OpenID Connect Core 3.1.3.7); its
 * audience, nonce and expiry are.
 */
#include <stdlib.h>
#include <string.h>
#include <strings.h>

#include <time.h>

#include "esp_crt_bundle.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "mbedtls/base64.h"
#include "sdkconfig.h"

#include "densftp.h"
#include "tinyden.h"

static const char *TAG = "kanidm";

#define MAX_RESPONSE (16 * 1024)
#define CACHE_ENTRIES 8
#define USER_MAX 64
#define ANON_RENEW_S (12 * 3600)
#define SESSION_ID_MAX 512
#define SECRET_MAX 2048 /* as in secrets.c */

typedef struct {
    char user[USER_MAX];
    int64_t fetched_us;
    bool allowed;  /* in the group (or no group configured) */
    char *keys;    /* NUL-separated authorized_keys lines, double-NUL terminated */
} cache_entry_t;

static cache_entry_t s_cache[CACHE_ENTRIES];
static SemaphoreHandle_t s_lock;
static char *s_auth_header;
static bool s_anonymous;     /* no API token: log in as anonymous */
static int64_t s_anon_at_us; /* when the anonymous session began */

/* ---- HTTP ---------------------------------------------------------------------------- */

typedef struct {
    char session_id[SESSION_ID_MAX];
} auth_hdr_t;

static esp_err_t on_event(esp_http_client_event_t *ev)
{
    auth_hdr_t *h = ev->user_data;
    if (h && ev->event_id == HTTP_EVENT_ON_HEADER && strcasecmp(ev->header_key, "X-KANIDM-AUTH-SESSION-ID") == 0) {
        snprintf(h->session_id, sizeof(h->session_id), "%s", ev->header_value);
    }
    return ESP_OK;
}

/*
 * GET path, or POST post_body (of type ctype) to it, into a new
 * NUL-terminated buffer. Returns the HTTP status, or -1. With auth set, sends
 * its session ID and keeps the one Kanidm answers with.
 */
static int request(const char *path, const char *post_body, const char *ctype, auth_hdr_t *auth, char **body)
{
    char url[256];
    snprintf(url, sizeof(url), "%s%s", CONFIG_TD_KANIDM_URL, path);
    esp_http_client_config_t cfg = {
        .url = url,
        .method = post_body ? HTTP_METHOD_POST : HTTP_METHOD_GET,
        .crt_bundle_attach = esp_crt_bundle_attach,
        .timeout_ms = 5000,
        /* Request headers carry the bearer token (anonymous ones are ~600 bytes) */
        .buffer_size_tx = SECRET_MAX + 1024,
        .event_handler = on_event,
        .user_data = auth,
    };
    *body = NULL;
    g_td.kanidm_requests++;
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    if (!c) {
        g_td.kanidm_errors++;
        return -1;
    }
    if (auth) {
        if (auth->session_id[0]) {
            esp_http_client_set_header(c, "X-KANIDM-AUTH-SESSION-ID", auth->session_id);
        }
    } else if (s_auth_header) {
        esp_http_client_set_header(c, "Authorization", s_auth_header);
    }
    esp_http_client_set_header(c, "Accept", "application/json");
    int post_len = post_body ? (int)strlen(post_body) : 0;
    if (post_body) {
        esp_http_client_set_header(c, "Content-Type", ctype);
    }
    int status = -1;
    char *buf = malloc(MAX_RESPONSE);
    if (buf && esp_http_client_open(c, post_len) == ESP_OK &&
        (!post_body || esp_http_client_write(c, post_body, post_len) == post_len)) {
        esp_http_client_fetch_headers(c);
        status = esp_http_client_get_status_code(c);
        int len = 0, n;
        while ((n = esp_http_client_read(c, buf + len, MAX_RESPONSE - 1 - len)) > 0) {
            len += n;
            if (len >= MAX_RESPONSE - 1) {
                ESP_LOGW(TAG, "%s: response too large", path);
                status = -1;
                break;
            }
        }
        if (n < 0) {
            status = -1;
        }
        buf[len] = '\0';
    }
    esp_http_client_cleanup(c);
    if (status < 0) {
        g_td.kanidm_errors++;
        free(buf);
        return -1;
    }
    *body = buf;
    return status;
}

/* Starts an anonymous session and makes its token s_auth_header. */
static bool anon_login(void)
{
    static const char *steps[] = {
        "{\"step\":{\"init\":\"anonymous\"}}",
        "{\"step\":{\"begin\":\"anonymous\"}}",
        "{\"step\":{\"cred\":\"anonymous\"}}",
    };
    auth_hdr_t *auth = calloc(1, sizeof(*auth));
    if (!auth) {
        return false;
    }
    char *body = NULL;
    int status = -1;
    for (size_t i = 0; i < sizeof(steps) / sizeof(steps[0]); i++) {
        free(body);
        status = request("/v1/auth", steps[i], "application/json", auth, &body);
        if (status != 200 || !auth->session_id[0]) {
            break;
        }
    }
    free(auth);
    const char *tok = status == 200 && body ? strstr(body, "\"success\":\"") : NULL;
    bool ok = false;
    if (tok) {
        tok += strlen("\"success\":\"");
        const char *end = strchr(tok, '"');
        char *hdr = end ? malloc(end - tok + 8) : NULL;
        if (hdr) {
            sprintf(hdr, "Bearer %.*s", (int)(end - tok), tok);
            free(s_auth_header);
            s_auth_header = hdr;
            s_anon_at_us = esp_timer_get_time();
            ok = true;
        }
    }
    free(body);
    if (!ok) {
        g_td.kanidm_errors++;
        ESP_LOGW(TAG, "anonymous login failed (HTTP %d)", status);
    }
    return ok;
}

/* GET path with the token or anonymous session. Returns the HTTP status, or -1. */
static int get(const char *path, char **body)
{
    *body = NULL;
    if (s_anonymous && (!s_auth_header || esp_timer_get_time() - s_anon_at_us > (int64_t)ANON_RENEW_S * 1000000) &&
        !anon_login()) {
        return -1;
    }
    int status = request(path, NULL, NULL, NULL, body);
    if (status == 401 && s_anonymous) {
        free(*body);
        *body = NULL;
        if (!anon_login()) {
            return -1;
        }
        status = request(path, NULL, NULL, NULL, body);
    }
    return status;
}

/*
 * Calls cb for each string in a JSON array of strings ("null" counts as
 * empty). Returns false if the text is not one. Escapes are decoded; \u
 * escapes become '?', which is fine for key lines and group names.
 */
static bool json_strings(const char *p, void (*cb)(const char *s, void *ctx), void *ctx)
{
    while (*p == ' ' || *p == '\n' || *p == '\r' || *p == '\t') p++;
    if (strncmp(p, "null", 4) == 0) {
        return true;
    }
    if (*p++ != '[') {
        return false;
    }
    char *tmp = malloc(strlen(p) + 1);
    if (!tmp) {
        return false;
    }
    bool ok = false;
    for (;;) {
        while (*p == ' ' || *p == '\n' || *p == '\r' || *p == '\t' || *p == ',') p++;
        if (*p == ']') {
            ok = true;
            break;
        }
        if (*p++ != '"') {
            break;
        }
        size_t o = 0;
        while (*p && *p != '"') {
            if (*p == '\\') {
                p++;
                switch (*p) {
                case 'n': tmp[o++] = '\n'; break;
                case 't': tmp[o++] = '\t'; break;
                case 'r': tmp[o++] = '\r'; break;
                case 'b': case 'f': tmp[o++] = ' '; break;
                case 'u':
                    for (int i = 0; i < 4 && p[1]; i++) p++;
                    tmp[o++] = '?';
                    break;
                case '\0': goto out;
                default: tmp[o++] = *p; break;
                }
                p++;
            } else {
                tmp[o++] = *p++;
            }
        }
        if (*p++ != '"') {
            break;
        }
        tmp[o] = '\0';
        cb(tmp, ctx);
    }
out:
    free(tmp);
    return ok;
}

/* ---- Lookups -------------------------------------------------------------------------- */

typedef struct {
    char *buf;
    size_t len, cap;
} keylist_t;

static void add_key(const char *line, void *ctx)
{
    keylist_t *k = ctx;
    size_t n = strlen(line) + 1;
    if (k->len + n + 1 > k->cap) {
        size_t cap = (k->cap + n + 1) * 2;
        char *nb = realloc(k->buf, cap);
        if (!nb) {
            return;
        }
        k->buf = nb;
        k->cap = cap;
    }
    memcpy(k->buf + k->len, line, n);
    k->len += n;
    k->buf[k->len] = '\0';
}

typedef struct {
    const char *group;
    bool found;
} group_match_t;

static void match_group(const char *spn, void *ctx)
{
    group_match_t *m = ctx;
    size_t n = strlen(m->group);
    /* "name@domain", or a bare name */
    if (strncmp(spn, m->group, n) == 0 && (spn[n] == '@' || spn[n] == '\0')) {
        m->found = true;
    }
}

/* Fetch a person's keys and group check into e. Returns false on errors. */
static bool fetch(const char *user, cache_entry_t *e)
{
    char path[128], *body;
    if (CONFIG_TD_KANIDM_GROUP[0]) {
        snprintf(path, sizeof(path), "/v1/person/%s/_attr/memberof", user);
        int status = get(path, &body);
        if (status == 404 || status == 403) {
            free(body);
            e->allowed = false;
            e->keys = NULL;
            return true; /* no such person: a cacheable no */
        }
        group_match_t m = {CONFIG_TD_KANIDM_GROUP, false};
        bool ok = status == 200 && json_strings(body, match_group, &m);
        free(body);
        if (!ok) {
            ESP_LOGW(TAG, "%s: group lookup failed (HTTP %d)", user, status);
            return false;
        }
        e->allowed = m.found;
        if (!m.found) {
            e->keys = NULL;
            return true;
        }
    } else {
        e->allowed = true;
    }
    snprintf(path, sizeof(path), "/v1/person/%s/_ssh_pubkeys", user);
    int status = get(path, &body);
    if (status == 404 || status == 403) {
        free(body);
        e->allowed = false;
        e->keys = NULL;
        return true;
    }
    keylist_t k = {0};
    bool ok = status == 200 && json_strings(body, add_key, &k);
    free(body);
    if (!ok) {
        free(k.buf);
        ESP_LOGW(TAG, "%s: key lookup failed (HTTP %d)", user, status);
        return false;
    }
    e->keys = k.buf;
    return true;
}

/* The cache entry for user, fetched if needed; NULL on errors. Call locked. */
static cache_entry_t *lookup(const char *user)
{
    int64_t now = esp_timer_get_time();
    cache_entry_t *e = NULL, *victim = NULL;
    for (int i = 0; i < CACHE_ENTRIES; i++) {
        cache_entry_t *c = &s_cache[i];
        if (c->user[0] && now - c->fetched_us > (int64_t)CONFIG_TD_KANIDM_CACHE_S * 1000000) {
            free(c->keys);
            memset(c, 0, sizeof(*c));
        }
        if (c->user[0] && strcmp(c->user, user) == 0) {
            e = c;
        }
        /* Reuse an empty slot, or else the oldest entry */
        if (!victim || (victim->user[0] && (!c->user[0] || c->fetched_us < victim->fetched_us))) {
            victim = c;
        }
    }
    if (!e) {
        /* Lookups are slow; other logins wait. Fine for a handful of users. */
        cache_entry_t fresh = {0};
        if (fetch(user, &fresh)) {
            free(victim->keys);
            *victim = fresh;
            strcpy(victim->user, user);
            victim->fetched_us = now;
            e = victim;
        }
    }
    return e;
}

bool td_kanidm_authorize(const char *user, const uint8_t *key, size_t key_len)
{
    if ((!s_auth_header && !s_anonymous) || strlen(user) >= USER_MAX) {
        return false;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    cache_entry_t *e = lookup(user);
    bool allowed = false;
    if (e && e->allowed && e->keys) {
        for (const char *line = e->keys; *line; line += strlen(line) + 1) {
            if (densftp_key_matches(line, key, key_len)) {
                allowed = true;
                break;
            }
        }
    }
    xSemaphoreGive(s_lock);
    return allowed;
}

bool td_kanidm_allowed(const char *user)
{
    if ((!s_auth_header && !s_anonymous) || strlen(user) >= USER_MAX) {
        return false;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    cache_entry_t *e = lookup(user);
    bool allowed = e && e->allowed;
    xSemaphoreGive(s_lock);
    return allowed;
}

/* ---- OAuth2 --------------------------------------------------------------------------- */

/* Appends s to out, percent-encoding all but RFC 3986's unreserved
 * characters. False if it didn't fit. */
static bool form_append(char *out, size_t cap, const char *s)
{
    static const char hex[] = "0123456789ABCDEF";
    size_t o = strlen(out);
    for (; *s; s++) {
        if (o + 4 > cap) {
            return false;
        }
        unsigned char c = (unsigned char)*s;
        if ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' ||
            c == '_' || c == '~') {
            out[o++] = (char)c;
        } else {
            out[o++] = '%';
            out[o++] = hex[c >> 4];
            out[o++] = hex[c & 15];
        }
    }
    out[o] = '\0';
    return true;
}

/* After `"key":` in a flat JSON object: the start of the value, or NULL. */
static const char *json_value(const char *json, const char *key)
{
    size_t n = strlen(key);
    for (const char *p = json; (p = strchr(p, '"')); p++) {
        if (strncmp(p + 1, key, n) == 0 && p[n + 1] == '"') {
            const char *v = p + n + 2;
            while (*v == ' ' || *v == '\t' || *v == '\n' || *v == '\r') v++;
            if (*v == ':') {
                v++;
                while (*v == ' ' || *v == '\t' || *v == '\n' || *v == '\r') v++;
                return v;
            }
        }
    }
    return NULL;
}

/* Decodes the JSON string at p (at its opening quote) into out. Returns the
 * character after it, or NULL if it isn't one or doesn't fit. */
static const char *json_string_at(const char *p, char *out, size_t cap)
{
    if (!p || *p++ != '"') {
        return NULL;
    }
    size_t o = 0;
    while (*p && *p != '"') {
        char c = *p++;
        if (c == '\\') {
            c = *p++;
            switch (c) {
            case 'n': c = '\n'; break;
            case 't': c = '\t'; break;
            case 'r': c = '\r'; break;
            case 'b': case 'f': c = ' '; break;
            case 'u':
                for (int i = 0; i < 4 && *p; i++) p++;
                c = '?';
                break;
            case '\0': return NULL;
            default: break;
            }
        }
        if (o + 1 >= cap) {
            return NULL;
        }
        out[o++] = c;
    }
    if (*p != '"') {
        return NULL;
    }
    out[o] = '\0';
    return p + 1;
}

static bool json_string(const char *json, const char *key, char *out, size_t cap)
{
    return json_string_at(json_value(json, key), out, cap) != NULL;
}

/* Is want the value of key, or one of the strings in its array? */
static bool json_has_string(const char *json, const char *key, const char *want)
{
    const char *p = json_value(json, key);
    char tmp[128];
    if (p && *p == '"') {
        return json_string_at(p, tmp, sizeof(tmp)) && strcmp(tmp, want) == 0;
    }
    if (!p || *p++ != '[') {
        return false;
    }
    for (;;) {
        while (*p == ' ' || *p == ',' || *p == '\n' || *p == '\r' || *p == '\t') p++;
        if (*p != '"' || !(p = json_string_at(p, tmp, sizeof(tmp)))) {
            return false;
        }
        if (strcmp(tmp, want) == 0) {
            return true;
        }
    }
}

/* The claims (JSON) of a JWT, in a new buffer. */
static char *jwt_claims(const char *jwt)
{
    const char *a = strchr(jwt, '.');
    const char *b = a ? strchr(a + 1, '.') : NULL;
    if (!b) {
        return NULL;
    }
    size_t n = (size_t)(b - a - 1);
    char *std = malloc(n + 4);
    char *out = malloc(n + 1);
    if (!std || !out) {
        free(std);
        free(out);
        return NULL;
    }
    /* base64url without padding to base64 */
    for (size_t i = 0; i < n; i++) {
        char c = a[1 + i];
        std[i] = c == '-' ? '+' : c == '_' ? '/' : c;
    }
    while (n % 4) std[n++] = '=';
    size_t olen = 0;
    int r = mbedtls_base64_decode((unsigned char *)out, n, &olen, (const unsigned char *)std, n);
    free(std);
    if (r != 0) {
        free(out);
        return NULL;
    }
    out[olen] = '\0';
    return out;
}

bool td_kanidm_oauth_login(const char *code, const char *verifier, const char *redirect_uri, const char *nonce,
                           char *user, size_t cap)
{
    /* Each value percent-encoded at most triples */
    size_t form_cap =
        128 + 3 * (strlen(CONFIG_TD_WEB_OAUTH_CLIENT) + strlen(code) + strlen(verifier) + strlen(redirect_uri));
    char *form = malloc(form_cap);
    if (!form) {
        return false;
    }
    strcpy(form, "grant_type=authorization_code&client_id=");
    bool fits = form_append(form, form_cap, CONFIG_TD_WEB_OAUTH_CLIENT);
    strlcat(form, "&code=", form_cap);
    fits = fits && form_append(form, form_cap, code);
    strlcat(form, "&code_verifier=", form_cap);
    fits = fits && form_append(form, form_cap, verifier);
    strlcat(form, "&redirect_uri=", form_cap);
    fits = fits && form_append(form, form_cap, redirect_uri);
    if (!fits) {
        ESP_LOGE(TAG, "OAuth2 token request too long");
        free(form);
        return false;
    }
    char *body = NULL;
    int status = request("/oauth2/token", form, "application/x-www-form-urlencoded", NULL, &body);
    free(form);
    char *jwt = status == 200 && body ? malloc(MAX_RESPONSE) : NULL;
    char *claims = jwt && json_string(body, "id_token", jwt, MAX_RESPONSE) ? jwt_claims(jwt) : NULL;
    free(jwt);
    if (!claims) {
        ESP_LOGW(TAG, "OAuth2 token request failed (HTTP %d)", status);
        free(body);
        return false;
    }
    free(body);

    char iss[160], want_iss[160], got_nonce[64];
    snprintf(want_iss, sizeof(want_iss), "%s/oauth2/openid/%s", CONFIG_TD_KANIDM_URL, CONFIG_TD_WEB_OAUTH_CLIENT);
    const char *exp = json_value(claims, "exp");
    bool ok = true;
    const char *why = NULL;
    if (!json_string(claims, "iss", iss, sizeof(iss)) || strcmp(iss, want_iss) != 0) {
        why = "issuer";
    } else if (!json_has_string(claims, "aud", CONFIG_TD_WEB_OAUTH_CLIENT)) {
        why = "audience";
    } else if (!json_string(claims, "nonce", got_nonce, sizeof(got_nonce)) || strcmp(got_nonce, nonce) != 0) {
        why = "nonce";
    } else if (!exp || (td_clock_synced() && strtoll(exp, NULL, 10) < (long long)time(NULL))) {
        why = "expiry";
    } else if (!json_string(claims, "preferred_username", user, cap)) {
        why = "preferred_username";
    }
    if (why) {
        ok = false;
        ESP_LOGW(TAG, "OAuth2: ID token refused (%s)", why);
    }
    free(claims);
    return ok;
}

void td_kanidm_init(void)
{
    s_lock = xSemaphoreCreateMutex();
#ifdef TD_KANIDM_TOKEN
    const char *build = TD_KANIDM_TOKEN;
#else
    const char *build = NULL;
#endif
    const char *token = td_secret("kanidm_token", build);
    if (token[0]) {
        s_auth_header = malloc(strlen(token) + 8);
        if (s_auth_header) {
            sprintf(s_auth_header, "Bearer %s", token);
        }
    } else {
        s_anonymous = true;
    }
    ESP_LOGI(TAG, "keys from %s (%s)%s%s", CONFIG_TD_KANIDM_URL, s_anonymous ? "anonymous" : "API token",
             CONFIG_TD_KANIDM_GROUP[0] ? ", group " : "", CONFIG_TD_KANIDM_GROUP);
}
