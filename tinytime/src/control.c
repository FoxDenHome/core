/*
 * Control panel on the metrics HTTP server.
 *
 *   GET  /          the panel (panel.html): live state from /status, and
 *                   buttons for the actions below
 *   POST /control   body: action=...&param=... (form encoded)
 *                   X-Tinytime-Nonce / X-Tinytime-Auth: signed like an OTA
 *                   upload, over the body (see ota.c), with a nonce from
 *                   GET /ota/nonce
 *
 * Actions:
 *   survey   start survey-in: min_dur (s), acc_limit_mm. Restarts one that runs.
 *   fix      switch to fixed mode at the position the survey found
 *   disable  timing mode off: the receiver solves for position every second
 *   save     save the receiver's configuration to its flash, so it survives a
 *            power cycle (includes the console UART being off, see gps.c)
 *   reboot   restart tinytime
 *
 * The receiver's answer (ACK or NAK) to a command shows up on /status under
 * gnss.last_config a moment later; this only reports that it was sent.
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "esp_http_server.h"
#include "esp_log.h"
#include "esp_system.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

#include "tinytime.h"

static const char *TAG = "control";

#define UBX_CFG 0x06
#define CFG_CFG 0x09
#define CFG_TMODE2 0x3D
#define BODY_MAX 256

extern const char panel_html_start[] asm("_binary_panel_html_start");
extern const char panel_html_end[] asm("_binary_panel_html_end");

static void put_u32(uint8_t *p, uint32_t v)
{
    p[0] = v;
    p[1] = v >> 8;
    p[2] = v >> 16;
    p[3] = v >> 24;
}

/* UBX-CFG-TMODE2. pos_cm: ECEF X, Y, Z for fixed mode. */
static esp_err_t send_tmode(uint8_t mode, const int32_t pos_cm[3], uint32_t fixed_acc_mm, uint32_t min_dur_s,
                            uint32_t acc_limit_mm)
{
    uint8_t p[28] = {mode};
    if (pos_cm) {
        for (int i = 0; i < 3; i++) {
            put_u32(p + 4 + 4 * i, (uint32_t)pos_cm[i]);
        }
    }
    put_u32(p + 16, fixed_acc_mm);
    put_u32(p + 20, min_dur_s);
    put_u32(p + 24, acc_limit_mm);
    return tt_gps_send_ubx(UBX_CFG, CFG_TMODE2, p, sizeof(p));
}

static void reboot_task(void *arg)
{
    vTaskDelay(pdMS_TO_TICKS(500));
    esp_restart();
}

static esp_err_t reply(httpd_req_t *req, const char *status, const char *msg)
{
    httpd_resp_set_status(req, status);
    httpd_resp_set_type(req, "text/plain");
    httpd_resp_set_hdr(req, "Cache-Control", "no-store");
    return httpd_resp_sendstr(req, msg);
}

static uint32_t param(const char *body, const char *key, uint32_t def)
{
    char v[16];
    if (httpd_query_key_value(body, key, v, sizeof(v)) != ESP_OK || !v[0]) {
        return def;
    }
    return (uint32_t)strtoul(v, NULL, 10);
}

static esp_err_t control_post(httpd_req_t *req)
{
    char body[BODY_MAX + 1];
    if (req->content_len == 0 || req->content_len > BODY_MAX) {
        return reply(req, "400 Bad Request", "bad body size");
    }
    size_t got = 0;
    while (got < req->content_len) {
        int n = httpd_req_recv(req, body + got, req->content_len - got);
        if (n == HTTPD_SOCK_ERR_TIMEOUT) {
            continue;
        }
        if (n <= 0) {
            return reply(req, "400 Bad Request", "receive failed");
        }
        got += n;
    }
    body[got] = '\0';
    const char *why = tt_ota_check_auth(req, body, got);
    if (why) {
        ESP_LOGW(TAG, "rejected: %s", why);
        return reply(req, "403 Forbidden", why);
    }

    char action[16];
    if (httpd_query_key_value(body, "action", action, sizeof(action)) != ESP_OK) {
        return reply(req, "400 Bad Request", "no action");
    }
    ESP_LOGI(TAG, "%s", body);
    esp_err_t err;
    if (strcmp(action, "survey") == 0) {
        const uint32_t min_dur = param(body, "min_dur", 3600);
        const uint32_t acc_mm = param(body, "acc_limit_mm", 2000);
        if (min_dur == 0 || acc_mm == 0) {
            return reply(req, "400 Bad Request", "min_dur and acc_limit_mm must be positive");
        }
        /* Off first: the receiver only starts a new survey on a mode change. */
        err = send_tmode(TT_TMODE_DISABLED, NULL, 0, 0, 0);
        if (err == ESP_OK) {
            vTaskDelay(pdMS_TO_TICKS(200));
            err = send_tmode(TT_TMODE_SURVEY_IN, NULL, 0, min_dur, acc_mm);
        }
    } else if (strcmp(action, "fix") == 0) {
        tt_gnss_t *g = malloc(sizeof(*g));
        if (!g) {
            return reply(req, "500 Internal Server Error", "out of memory");
        }
        tt_gps_snapshot(g);
        if (!g->svin_us || !g->svin_valid) {
            free(g);
            return reply(req, "409 Conflict", "no valid survey result yet");
        }
        int32_t pos[3] = {g->svin_mean_cm[0], g->svin_mean_cm[1], g->svin_mean_cm[2]};
        /* The survey's standard deviation, which is what u-blox puts here. */
        uint32_t acc_mm = 1;
        while ((uint64_t)acc_mm * acc_mm < g->svin_mean_var_mm2) {
            acc_mm++;
        }
        free(g);
        err = send_tmode(TT_TMODE_FIXED, pos, acc_mm, 0, 0);
    } else if (strcmp(action, "disable") == 0) {
        err = send_tmode(TT_TMODE_DISABLED, NULL, 0, 0, 0);
    } else if (strcmp(action, "save") == 0) {
        /* UBX-CFG-CFG: save all sections to BBR, flash, EEPROM, SPI flash
         * (the receiver uses whichever it has). */
        uint8_t p[13] = {0};
        put_u32(p + 4, 0x00001F1F);
        p[12] = 0x17;
        err = tt_gps_send_ubx(UBX_CFG, CFG_CFG, p, sizeof(p));
    } else if (strcmp(action, "reboot") == 0) {
        reply(req, "200 OK", "rebooting\n");
        xTaskCreate(reboot_task, "reboot", 2048, NULL, 5, NULL);
        return ESP_OK;
    } else {
        return reply(req, "400 Bad Request", "unknown action");
    }
    if (err != ESP_OK) {
        return reply(req, "502 Bad Gateway", "sending to the receiver failed");
    }
    return reply(req, "200 OK", "sent\n");
}

static esp_err_t panel_get(httpd_req_t *req)
{
    httpd_resp_set_type(req, "text/html; charset=utf-8");
    httpd_resp_set_hdr(req, "Cache-Control", "no-cache");
    return httpd_resp_send(req, panel_html_start, panel_html_end - panel_html_start);
}

void tt_control_register(httpd_handle_t server)
{
    const httpd_uri_t panel = {.uri = "/", .method = HTTP_GET, .handler = panel_get};
    const httpd_uri_t post = {.uri = "/control", .method = HTTP_POST, .handler = control_post};
    httpd_register_uri_handler(server, &panel);
    httpd_register_uri_handler(server, &post);
}
