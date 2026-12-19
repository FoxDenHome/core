/*
 * Prometheus text exposition on GET /metrics. Stands in for ntpi's
 * node-exporter textfile metrics.
 *
 * Only series with a fixed set of labels go here. Per-satellite and
 * per-client detail is on /status (status.c).
 */
#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>

#include "esp_app_desc.h"
#include "esp_http_server.h"
#include "esp_log.h"
#include "esp_system.h"
#include "esp_timer.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "metrics";

/* The full output is about 10 KiB. Leave room for longer values and new metrics. */
#define BUF_LEN 16384

/* Clients count as active if seen this recently. 1024 s is NTP's longest
 * usual poll interval. */
#define NTP_ACTIVE_US (1024LL * 1000 * 1000)
#define PTP_ACTIVE_US (60LL * 1000 * 1000)

static int append(char *buf, int off, const char *name, const char *type, const char *help, double value)
{
    if (off >= BUF_LEN) {
        return off;
    }
    int n = snprintf(buf + off, BUF_LEN - off, "# HELP %s %s\n# TYPE %s %s\n%s %.17g\n",
                     name, help, name, type, name, value);
    return n > 0 ? off + n : off;
}

static int header(char *buf, int off, const char *name, const char *type, const char *help)
{
    if (off >= BUF_LEN) {
        return off;
    }
    int n = snprintf(buf + off, BUF_LEN - off, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, type);
    return n > 0 ? off + n : off;
}

/* One sample of a metric whose header() came before. labels is "a=\"b\"". */
static int sample(char *buf, int off, const char *name, const char *labels, double value)
{
    if (off >= BUF_LEN) {
        return off;
    }
    int n = snprintf(buf + off, BUF_LEN - off, "%s{%s} %.17g\n", name, labels, value);
    return n > 0 ? off + n : off;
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
    case ESP_RST_BROWNOUT: return "brownout";
    default: return "unknown";
    }
}

static const char *const GNSS_NAMES[TT_GNSS_COUNT] = {"GPS", "SBAS", "Galileo", "BeiDou", "IMES", "QZSS", "GLONASS"};
static const char *const PTP_MSG_NAMES[TT_PTP_MSG_COUNT] = {"Sync", "Delay_Req", "Follow_Up", "Delay_Resp", "Announce"};

/* Snapshots for one scrape, on the heap. */
typedef struct {
    tt_gnss_t gnss;
    tt_sources_t src;
    tt_ntp_client_t ntp[TT_NTP_MAX_CLIENTS];
    tt_ptp_peer_t peers[TT_PTP_MAX_PEERS];
    tt_ptp_counters_t ptp;
} detail_t;

static esp_err_t metrics_get(httpd_req_t *req)
{
    char *buf = malloc(BUF_LEN);
    detail_t *d = calloc(1, sizeof(*d));
    if (!buf || !d) {
        free(buf);
        free(d);
        return httpd_resp_send_500(req);
    }
    const tt_status_t s = g_tt;
    tt_gps_snapshot(&d->gnss);
    tt_pps_sources(&d->src);
    const int n_ntp = tt_ntp_clients(d->ntp, TT_NTP_MAX_CLIENTS);
    const int n_peers = tt_ptp_peers(d->peers, TT_PTP_MAX_PEERS, &d->ptp);
    const int64_t now = esp_timer_get_time();
    const tt_gnss_t *g = &d->gnss;
    int o = snprintf(buf, BUF_LEN,
                     "# HELP tinytime_build_info Firmware version\n# TYPE tinytime_build_info gauge\n"
                     "tinytime_build_info{version=\"%s\"} 1\n",
                     esp_app_get_description()->version);
#define G(name, help, v) o = append(buf, o, "tinytime_" name, "gauge", help, (double)(v))
#define C(name, help, v) o = append(buf, o, "tinytime_" name, "counter", help, (double)(v))
    G("uptime_seconds", "Seconds since boot", esp_timer_get_time() / 1e6);
    G("free_heap_bytes", "Free heap", esp_get_free_heap_size());
    {
        char labels[32];
        snprintf(labels, sizeof(labels), "reason=\"%s\"", reset_reason());
        o = header(buf, o, "tinytime_reset_reason", "gauge", "Why the device last started");
        o = sample(buf, o, "tinytime_reset_reason", labels, 1);
    }

    C("nmea_lines_total", "NMEA lines received", s.nmea_lines);
    C("nmea_bad_checksum_total", "NMEA lines with a bad checksum", s.nmea_bad_checksum);
    C("gps_i2c_errors_total", "Failed I2C transfers to the GPS receiver", s.gps_i2c_errors);
    C("gps_rmc_valid_total", "Valid RMC sentences", s.rmc_valid);
    G("gps_fix", "1 if the last RMC reported a valid fix", s.gps_fix);
    G("gps_fix_quality", "GGA fix quality", s.gps_fix_quality);
    G("gps_satellites", "Satellites used, from GGA", s.gps_satellites);
    G("gps_hdop", "Horizontal dilution of precision, from GGA", s.gps_hdop);

    if (g->sat_us) {
        /* Counted per constellation, like gpsd_satellites. */
        int used[TT_GNSS_COUNT] = {0}, unused[TT_GNSS_COUNT] = {0}, tracked = 0, n_cno = 0;
        double cno_sum = 0;
        for (int i = 0; i < g->num_sats; i++) {
            const tt_sat_t *sat = &g->sats[i];
            if (sat->gnss >= TT_GNSS_COUNT) {
                continue;
            }
            if (TT_SAT_USED(sat->flags)) {
                used[sat->gnss]++;
                cno_sum += sat->cno;
                n_cno++;
            } else {
                unused[sat->gnss]++;
            }
            tracked += sat->cno > 0;
        }
        G("gps_satellites_visible", "Satellites in view, from UBX-NAV-SAT", g->num_sats);
        G("gps_satellites_tracked", "Satellites with a signal", tracked);
        if (n_cno) {
            G("gps_used_cno_mean_dbhz", "Mean carrier-to-noise density of the satellites used", cno_sum / n_cno);
        }
        o = header(buf, o, "tinytime_gps_constellation_satellites", "gauge", "Satellites in view per constellation");
        for (int i = 0; i < TT_GNSS_COUNT; i++) {
            if (used[i] + unused[i] == 0) {
                continue;
            }
            char labels[64];
            snprintf(labels, sizeof(labels), "gnss=\"%s\",used=\"true\"", GNSS_NAMES[i]);
            o = sample(buf, o, "tinytime_gps_constellation_satellites", labels, used[i]);
            snprintf(labels, sizeof(labels), "gnss=\"%s\",used=\"false\"", GNSS_NAMES[i]);
            o = sample(buf, o, "tinytime_gps_constellation_satellites", labels, unused[i]);
        }
    }
    if (g->dop_us) {
        o = header(buf, o, "tinytime_gps_dop", "gauge", "Dilution of precision, from UBX-NAV-DOP");
        const struct { const char *t; uint16_t v; } dops[] = {
            {"g", g->gdop}, {"p", g->pdop}, {"t", g->tdop}, {"v", g->vdop}, {"h", g->hdop}};
        for (size_t i = 0; i < sizeof(dops) / sizeof(dops[0]); i++) {
            char labels[16];
            snprintf(labels, sizeof(labels), "type=\"%s\"", dops[i].t);
            o = sample(buf, o, "tinytime_gps_dop", labels, dops[i].v / 100.0);
        }
    }
    if (g->clock_us) {
        G("gps_time_accuracy_seconds", "Receiver's time accuracy estimate, from UBX-NAV-CLOCK", g->t_acc_ns / 1e9);
        G("gps_clock_bias_seconds", "Receiver clock bias, from UBX-NAV-CLOCK", g->clk_bias_ns / 1e9);
        G("gps_clock_drift", "Receiver clock drift in s/s, from UBX-NAV-CLOCK", g->clk_drift_nsps / 1e9);
    }
    if (g->tp_us) {
        G("gps_pps_quantization_error_seconds", "Quantization error of the next PPS edge, from UBX-TIM-TP", g->qerr_ps / 1e12);
    }
    if (g->hw_us) {
        G("gps_antenna_status", "Antenna status: 0 init, 1 unknown, 2 ok, 3 short, 4 open", g->ant_status);
        G("gps_antenna_power", "Antenna power: 0 off, 1 on, 2 unknown", g->ant_power);
        G("gps_jamming_state", "Jamming: 0 unknown, 1 ok, 2 warning, 3 critical", g->jam_state);
        G("gps_jamming_indicator", "CW jamming indicator, 0 (none) to 255", g->jam_ind);
        G("gps_noise_per_ms", "Noise level from UBX-MON-HW", g->noise_per_ms);
        G("gps_agc_count", "AGC monitor, 0 to 8191", g->agc_cnt);
    }
    if (g->svin_us) {
        G("gps_survey_active", "1 while the receiver's survey-in runs", g->svin_active);
        G("gps_survey_valid", "1 once the survey-in position is valid", g->svin_valid);
    }
    if (g->ls_us && g->ls_valid) {
        G("gps_leap_seconds", "GPS-UTC leap seconds, from UBX-NAV-TIMELS", g->ls_current);
    }

    C("pps_edges_total", "PPS edges seen", s.pps_edges);
    C("pps_matched_total", "PPS edges labelled with an RMC time and fed to the servo", s.pps_matched);
    C("clock_steps_total", "Times the PTP clock was stepped", s.clock_steps);
    G("pps_present", "1 if PPS edges are arriving", s.pps_present);
    G("locked", "1 if the PTP clock is locked to GPS", s.locked);
    G("offset_seconds", "PTP clock minus GPS at the last PPS edge", s.last_offset_ns / 1e9);
    G("frequency_ppb", "Frequency correction applied to the PTP clock", s.freq_ppb);
    C("phc_pps_edges_total", "PPS edges from the PTP clock's own PPS output, captured", s.phc_pps_edges);
    C("pps_qerr_applied_total", "PPS samples corrected with the receiver's quantization error", s.pps_qerr_applied);
    G("pps_reach", "PPS edges captured in the last 8 seconds, as a bit mask", d->src.pps.reach);
    G("nmea_reach", "RMC sentences in the last 8 seconds, as a bit mask", d->src.nmea.reach);
    G("servo_drift_ppb", "PI servo's integral term: the oscillator's estimated error", d->src.drift_ppb);
    if (d->src.pps.samples) {
        G("offset_window_samples", "PPS offsets in the statistics window", d->src.pps.samples);
        G("offset_mean_seconds", "Mean PPS offset over the window", d->src.pps.mean_ns / 1e9);
        G("offset_stddev_seconds", "Standard deviation of the PPS offset over the window", d->src.pps.stddev_ns / 1e9);
        G("offset_rms_seconds", "RMS PPS offset over the window", d->src.pps.rms_ns / 1e9);
        G("offset_min_seconds", "Lowest PPS offset in the window", d->src.pps.min_ns / 1e9);
        G("offset_max_seconds", "Highest PPS offset in the window", d->src.pps.max_ns / 1e9);
        G("offset_raw_stddev_seconds", "Standard deviation of the PPS offset without the qErr correction", d->src.pps_raw.stddev_ns / 1e9);
    }
    if (d->src.nmea.samples) {
        G("nmea_delay_seconds", "Mean delay from a PPS edge to the RMC labelling it", d->src.nmea.mean_ns / 1e9);
    }

    C("ntp_requests_total", "NTP packets received", s.ntp_requests);
    C("ntp_replies_total", "NTP replies sent", s.ntp_replies);
    C("ntp_dropped_unsynced_total", "NTP requests dropped while not locked", s.ntp_dropped_unsynced);
    C("ntp_malformed_total", "NTP packets that were not valid client requests", s.ntp_malformed);
    o = header(buf, o, "tinytime_ntp_rx_timestamps_total", "counter",
               "NTP replies by source of their receive timestamp");
    o = sample(buf, o, "tinytime_ntp_rx_timestamps_total", "source=\"hardware\"", s.ntp_rx_hw);
    o = sample(buf, o, "tinytime_ntp_rx_timestamps_total", "source=\"software\"", s.ntp_rx_sw);

    int ntp_active = 0;
    for (int i = 0; i < n_ntp; i++) {
        ntp_active += now - d->ntp[i].last_us < NTP_ACTIVE_US;
    }
    G("ntp_clients", "NTP clients seen in the last 1024 s (at most the table size)", ntp_active);

    G("ptp_running", "1 if the PTP grandmaster is running", s.ptp_running);
    o = header(buf, o, "tinytime_ptp_tx_messages_total", "counter", "PTP messages sent");
    for (int i = 0; i < TT_PTP_MSG_COUNT; i++) {
        char labels[32];
        snprintf(labels, sizeof(labels), "type=\"%s\"", PTP_MSG_NAMES[i]);
        o = sample(buf, o, "tinytime_ptp_tx_messages_total", labels, d->ptp.tx[i]);
    }
    o = header(buf, o, "tinytime_ptp_rx_messages_total", "counter", "PTP messages received in the domain");
    for (int i = 0; i < TT_PTP_MSG_COUNT; i++) {
        char labels[32];
        snprintf(labels, sizeof(labels), "type=\"%s\"", PTP_MSG_NAMES[i]);
        o = sample(buf, o, "tinytime_ptp_rx_messages_total", labels, d->ptp.rx[i]);
    }
    C("ptp_tx_errors_total", "PTP messages that failed to send", d->ptp.tx_errors);
    C("ptp_restarts_total", "Times ptpd exited and was restarted", d->ptp.restarts);
    int ptp_clients = 0, ptp_masters = 0;
    for (int i = 0; i < n_peers; i++) {
        if (now - d->peers[i].last_us < PTP_ACTIVE_US) {
            if (d->peers[i].master) {
                ptp_masters++;
            } else {
                ptp_clients++;
            }
        }
    }
    G("ptp_clients", "PTP clients that sent a Delay_Req in the last 60 s", ptp_clients);
    G("ptp_foreign_masters", "Other clocks that announced in the domain in the last 60 s", ptp_masters);
#if CONFIG_TT_PTP_ENABLE
    G("ptp_domain_number", "PTP domain", CONFIG_NETUTILS_PTPD_DOMAIN);
    G("ptp_priority1", "Announced priority1", CONFIG_NETUTILS_PTPD_PRIORITY1);
    G("ptp_clock_class", "Announced clockClass", CONFIG_NETUTILS_PTPD_CLASS);
    G("ptp_clock_accuracy", "Announced clockAccuracy", CONFIG_NETUTILS_PTPD_ACCURACY);
#endif
    G("ptp_utc_offset_seconds", "Announced currentUtcOffset (TAI minus UTC)", CONFIG_TT_UTC_TAI_OFFSET);
#undef G
#undef C

    if (o >= BUF_LEN) {
        /* A cut-off line would fail the whole scrape anyway: say so plainly. */
        ESP_LOGE(TAG, "metrics need more than %d bytes", BUF_LEN);
        free(buf);
        free(d);
        return httpd_resp_send_500(req);
    }

    httpd_resp_set_type(req, "text/plain; version=0.0.4");
    esp_err_t err = httpd_resp_send(req, buf, o);
    free(buf);
    free(d);
    return err;
}

void tt_metrics_start(void)
{
    httpd_config_t cfg = HTTPD_DEFAULT_CONFIG();
    cfg.server_port = CONFIG_TT_METRICS_PORT;
    cfg.stack_size = 8192; /* the OTA handler streams through a 2 KiB buffer */
    /* Within the socket budget in sdkconfig.defaults. Browsers, the control
     * panel's 2 s poll and scrapers hold keep-alive connections open: when all
     * slots are taken, close the least recently used one rather than stop
     * accepting, and let TCP keepalive reap peers that went away. */
    cfg.max_open_sockets = 24;
    cfg.backlog_conn = 16;
    cfg.lru_purge_enable = true;
    cfg.keep_alive_enable = true;
    cfg.keep_alive_idle = 30;
    cfg.keep_alive_interval = 5;
    cfg.keep_alive_count = 3;
    httpd_handle_t server = NULL;
    if (httpd_start(&server, &cfg) != ESP_OK) {
        ESP_LOGE(TAG, "httpd start failed");
        return;
    }
    const httpd_uri_t uri = {.uri = "/metrics", .method = HTTP_GET, .handler = metrics_get};
    httpd_register_uri_handler(server, &uri);
    tt_status_register(server);
    tt_ota_register(server);
    tt_control_register(server);
    ESP_LOGI(TAG, "serving /, /metrics, /status, /control and /ota on port %d", CONFIG_TT_METRICS_PORT);
}
