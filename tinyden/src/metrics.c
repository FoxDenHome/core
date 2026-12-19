/*
 * Prometheus text exposition on GET /metrics: firmware, SFTP and Kanidm
 * counters, and the mirror's health.
 */
#include <inttypes.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>

#include "esp_app_desc.h"
#include "esp_heap_caps.h"
#include "esp_http_server.h"
#include "esp_log.h"
#include "esp_system.h"
#include "esp_timer.h"
#include "sdkconfig.h"

#include "tinyden.h"

static const char *TAG = "metrics";

#define BUF_LEN 8192

typedef struct {
    char *buf;
    int off;
} out_t;

static void outf(out_t *o, const char *fmt, ...) __attribute__((format(printf, 2, 3)));
static void outf(out_t *o, const char *fmt, ...)
{
    if (o->off >= BUF_LEN) {
        return;
    }
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(o->buf + o->off, BUF_LEN - o->off, fmt, ap);
    va_end(ap);
    o->off = n > 0 ? o->off + n : BUF_LEN;
}

static void metric(out_t *o, const char *name, const char *type, const char *help, double v)
{
    outf(o, "# HELP tinyden_%s %s\n# TYPE tinyden_%s %s\ntinyden_%s %.17g\n", name, help, name, type, name, v);
}

static void header(out_t *o, const char *name, const char *type, const char *help)
{
    outf(o, "# HELP tinyden_%s %s\n# TYPE tinyden_%s %s\n", name, help, name, type);
}

static void fs_metrics(out_t *o)
{
    denfs_status *st = malloc(sizeof(*st));
    if (!st) {
        return;
    }
    denfs *fs = td_storage_lock(NULL);
    if (fs) {
        denfs_get_status(fs, st);
    }
    td_storage_unlock();
    metric(o, "mounted", "gauge", "1 if the filesystem is mounted", fs != NULL);
    if (!fs) {
        free(st);
        return;
    }
    metric(o, "readonly", "gauge", "1 if mounted read-only", st->readonly);
    metric(o, "degraded", "gauge", "1 if a mirror member is missing or out of sync", st->degraded);
    metric(o, "failed", "gauge", "1 if writes failed on every member", st->failed);
    metric(o, "generation", "counter", "Filesystem commits", (double)st->gen);
    metric(o, "size_bytes", "gauge", "Filesystem size", (double)st->total_blocks * st->block_size);
    metric(o, "free_bytes", "gauge", "Free space", (double)st->free_blocks * st->block_size);
    metric(o, "unrecoverable_reads_total", "counter", "Reads where no copy matched its checksum",
           (double)st->unrecoverable);
    metric(o, "scrub_running", "gauge", "1 while a scrub runs", st->scrub_running);
    metric(o, "scrub_last_finished_seconds", "gauge", "When the last scrub finished (0: not since boot)",
           (double)st->scrub_finished);
    metric(o, "scrub_bytes", "gauge", "Bytes checked by the current or last scrub", (double)st->scrub_bytes);
    metric(o, "scrub_last_repaired", "gauge", "Copies the last finished scrub repaired",
           (double)st->last_scrub_repaired);
    metric(o, "scrub_last_unrecoverable", "gauge", "Items the last finished scrub could not repair",
           (double)st->last_scrub_unrecoverable);

    static const char *states[] = {"empty", "active", "missing", "resilver"};
    header(o, "member_state", "gauge", "1 for each member's state");
    for (int i = 0; i < st->ndevs; i++) {
        int s = st->devs[i].state;
        outf(o, "tinyden_member_state{slot=\"%d\",device=\"%s\",state=\"%s\",present=\"%d\",diverged=\"%d\"} 1\n",
             i, st->devs[i].name, s >= 0 && s < 4 ? states[s] : "unknown", st->devs[i].present,
             st->devs[i].diverged);
    }
#define PER_MEMBER(field, name, help)                                                                       \
    header(o, name, "counter", help);                                                                       \
    for (int i = 0; i < st->ndevs; i++) {                                                                   \
        outf(o, "tinyden_" name "{slot=\"%d\"} %" PRIu64 "\n", i, st->devs[i].field);                     \
    }
    PER_MEMBER(read_errors, "member_read_errors_total", "Failed reads per member")
    PER_MEMBER(write_errors, "member_write_errors_total", "Failed writes per member")
    PER_MEMBER(csum_errors, "member_checksum_errors_total", "Blocks that failed their checksum per member")
    PER_MEMBER(repaired, "member_repaired_total", "Bad copies rewritten from a good one per member")
#undef PER_MEMBER
    free(st);
}

static const char *reset_reason(void)
{
    switch (esp_reset_reason()) {
    case ESP_RST_POWERON: return "poweron";
    case ESP_RST_EXT: return "external";
    case ESP_RST_SW: return "software";
    case ESP_RST_PANIC: return "panic";
    case ESP_RST_INT_WDT: return "int_wdt";
    case ESP_RST_TASK_WDT: return "task_wdt";
    case ESP_RST_WDT: return "wdt";
    case ESP_RST_DEEPSLEEP: return "deepsleep";
    case ESP_RST_BROWNOUT: return "brownout";
    case ESP_RST_SDIO: return "sdio";
    default: return "unknown";
    }
}

static esp_err_t metrics_get(httpd_req_t *req)
{
    out_t o = {malloc(BUF_LEN), 0};
    if (!o.buf) {
        return httpd_resp_send_500(req);
    }
    const td_status_t s = g_td;
    outf(&o,
         "# HELP tinyden_build_info Firmware version and SSH host key\n# TYPE tinyden_build_info gauge\n"
         "tinyden_build_info{version=\"%s\",host_key=\"%s\"} 1\n",
         esp_app_get_description()->version, td_sftp_host_key_fingerprint());
    metric(&o, "uptime_seconds", "gauge", "Seconds since boot", esp_timer_get_time() / 1e6);
    metric(&o, "free_heap_bytes", "gauge", "Free heap", esp_get_free_heap_size());
    /* Internal RAM is the scarce part (TLS, hardware AES, network buffers, DMA) */
    metric(&o, "internal_free_bytes", "gauge", "Free internal RAM", heap_caps_get_free_size(MALLOC_CAP_INTERNAL));
    metric(&o, "internal_min_free_bytes", "gauge", "Least free internal RAM since boot",
           heap_caps_get_minimum_free_size(MALLOC_CAP_INTERNAL));
    metric(&o, "usb_sticks", "gauge", "USB mass storage devices attached", s.sticks_attached);
    metric(&o, "usb_devices", "gauge", "Devices on the USB bus, the hub included", td_storage_usb_devices());
    metric(&o, "usb_ports_wedged", "gauge", "Hub ports with a stick that needs a power cycle", td_usb_ports_wedged());
    metric(&o, "usb_ports_wedged_total", "counter", "Hub ports found with a wedged stick since power-on",
           td_usb_ports_wedged_total());
    metric(&o, "power_cycle_wanted", "gauge", "The USB sticks need a power cycle (pings are not answered)",
           td_usb_power_cycle_wanted());
    metric(&o, "usb_watchdog_restarts", "gauge", "Restarts in a row because no USB stick turned up",
           td_storage_watchdog_restarts());
    outf(&o, "# HELP tinyden_reset_reason Why the device last started\n# TYPE tinyden_reset_reason gauge\n"
             "tinyden_reset_reason{reason=\"%s\"} 1\n", reset_reason());
    metric(&o, "usb_io_errors_total", "counter", "Failed USB reads and writes", s.stick_io_errors);
    metric(&o, "mounts_total", "counter", "Times the filesystem was mounted", s.mounts);
    metric(&o, "sftp_sessions", "gauge", "Open SSH connections", s.sftp_sessions_active);
    metric(&o, "sftp_sessions_total", "counter", "SSH connections accepted", s.sftp_sessions_total);
    metric(&o, "sftp_sessions_refused_total", "counter", "SSH connections refused (too many)",
           s.sftp_sessions_refused);
    metric(&o, "ssh_keys_rejected_total", "counter", "Public keys offered at login and refused", s.keys_rejected);
    metric(&o, "hw_aes_gcm", "gauge", "SSH's AES-GCM runs on the AES engine (passed its self-test at boot)",
           td_hwcrypto_active());
    metric(&o, "web_sessions", "gauge", "Web UI logins that haven't expired", s.web_sessions);
    metric(&o, "web_logins_total", "counter", "Web UI logins", s.web_logins_total);
    metric(&o, "web_logins_refused_total", "counter", "Web UI logins refused", s.web_logins_refused);
    metric(&o, "web_cert_expiry_timestamp_seconds", "gauge",
           "When the web UI's certificate expires (0: none)", (double)td_cert_expiry());
    metric(&o, "kanidm_requests_total", "counter", "Requests to Kanidm", s.kanidm_requests);
    metric(&o, "kanidm_errors_total", "counter", "Requests to Kanidm that failed", s.kanidm_errors);
    fs_metrics(&o);

    if (o.off >= BUF_LEN) {
        ESP_LOGE(TAG, "metrics need more than %d bytes", BUF_LEN);
        free(o.buf);
        return httpd_resp_send_500(req);
    }
    httpd_resp_set_type(req, "text/plain; version=0.0.4");
    esp_err_t err = httpd_resp_send(req, o.buf, o.off);
    free(o.buf);
    return err;
}

void td_metrics_start(void)
{
    httpd_config_t cfg = HTTPD_DEFAULT_CONFIG();
    cfg.server_port = CONFIG_TD_METRICS_PORT;
    cfg.stack_size = 8192; /* the OTA handler streams through a 2 KiB buffer */
    httpd_handle_t server = NULL;
    if (httpd_start(&server, &cfg) != ESP_OK) {
        ESP_LOGE(TAG, "httpd start failed");
        return;
    }
    const httpd_uri_t uri = {.uri = "/metrics", .method = HTTP_GET, .handler = metrics_get};
    httpd_register_uri_handler(server, &uri);
    td_ota_register(server);
    td_cert_register(server);
    td_web_register_http(server);
    ESP_LOGI(TAG, "serving /metrics, /ota, /restart, /cert and / (to the web UI) on port %d", CONFIG_TD_METRICS_PORT);
}
