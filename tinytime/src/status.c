/*
 * GET /status: everything the rack dashboard shows that would not suit
 * Prometheus, as one JSON document. Time source statistics with the recent
 * offset history, every satellite in view, the NTP clients by address and the
 * PTP clients by port identity. Per-address and per-satellite series would
 * grow Prometheus without bound, so /metrics only carries aggregates of these.
 *
 * Ages ("*_age_s", "last_s") are seconds before the response, null when the
 * thing was never seen.
 */
#include <inttypes.h>
#include <math.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "esp_app_desc.h"
#include "esp_http_server.h"
#include "esp_timer.h"
#include "lwip/sockets.h"
#include "sdkconfig.h"

#include "tinytime.h"

/* Output is buffered and sent in chunks of about this size. */
#define CHUNK 1400

typedef struct {
    httpd_req_t *req;
    esp_err_t err;
    int len;
    bool comma; /* the next value needs a separating comma */
    char buf[CHUNK + 256];
} json_t;

static void flush(json_t *j)
{
    if (j->len && j->err == ESP_OK) {
        j->err = httpd_resp_send_chunk(j->req, j->buf, j->len);
    }
    j->len = 0;
}

static void out(json_t *j, const char *fmt, ...)
{
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(j->buf + j->len, sizeof(j->buf) - j->len, fmt, ap);
    va_end(ap);
    if (n < 0) {
        return;
    }
    if (j->len + n >= (int)sizeof(j->buf)) {
        /* Didn't fit: flush and redo it into the empty buffer. Every single
         * write is far below the buffer size. */
        flush(j);
        va_start(ap, fmt);
        n = vsnprintf(j->buf, sizeof(j->buf), fmt, ap);
        va_end(ap);
        if (n < 0 || n >= (int)sizeof(j->buf)) {
            return;
        }
    }
    j->len += n;
    if (j->len >= CHUNK) {
        flush(j);
    }
}

/* Starts a member ("key": ...) or, with key NULL, an array element. */
static void key(json_t *j, const char *k)
{
    if (j->comma) {
        out(j, ",");
    }
    if (k) {
        out(j, "\"%s\":", k);
    }
    j->comma = true;
}

static void open_obj(json_t *j, const char *k)
{
    key(j, k);
    out(j, "{");
    j->comma = false;
}

static void open_arr(json_t *j, const char *k)
{
    key(j, k);
    out(j, "[");
    j->comma = false;
}

static void close_obj(json_t *j)
{
    out(j, "}");
    j->comma = true;
}

static void close_arr(json_t *j)
{
    out(j, "]");
    j->comma = true;
}

static void j_int(json_t *j, const char *k, int64_t v)
{
    key(j, k);
    out(j, "%" PRId64, v);
}

static void j_num(json_t *j, const char *k, double v)
{
    key(j, k);
    out(j, "%.10g", v);
}

static void j_bool(json_t *j, const char *k, bool v)
{
    key(j, k);
    out(j, v ? "true" : "false");
}

/* Only for strings without characters that need escaping. */
static void j_str(json_t *j, const char *k, const char *v)
{
    key(j, k);
    out(j, "\"%s\"", v);
}

static void j_age(json_t *j, const char *k, int64_t then_us, int64_t now_us)
{
    key(j, k);
    if (then_us) {
        out(j, "%.3f", (now_us - then_us) / 1e6);
    } else {
        out(j, "null");
    }
}

static void source(json_t *j, const char *name, const tt_source_stats_t *s, int64_t now)
{
    open_obj(j, NULL);
    j_str(j, "name", name);
    j_int(j, "reach", s->reach);
    j_age(j, "last_s", s->last_us, now);
    j_int(j, "samples", s->samples);
    if (s->samples) {
        j_int(j, "last_ns", s->last_ns);
        j_num(j, "mean_ns", s->mean_ns);
        j_num(j, "stddev_ns", s->stddev_ns);
        j_num(j, "rms_ns", s->rms_ns);
        j_int(j, "min_ns", s->min_ns);
        j_int(j, "max_ns", s->max_ns);
    }
    close_obj(j);
}

static const char *const GNSS_NAMES[TT_GNSS_COUNT] = {"GPS", "SBAS", "Galileo", "BeiDou", "IMES", "QZSS", "GLONASS"};

static const char *gnss_name(uint8_t id)
{
    return id < TT_GNSS_COUNT ? GNSS_NAMES[id] : "unknown";
}

static void gnss(json_t *j, const tt_gnss_t *g, int64_t now)
{
    open_obj(j, "gnss");
    j_bool(j, "fix", g_tt.gps_fix);
    j_int(j, "fix_quality", g_tt.gps_fix_quality);
    j_int(j, "used", g_tt.gps_satellites);

    if (g->dop_us) {
        open_obj(j, "dop");
        j_age(j, "age_s", g->dop_us, now);
        j_num(j, "g", g->gdop / 100.0);
        j_num(j, "p", g->pdop / 100.0);
        j_num(j, "t", g->tdop / 100.0);
        j_num(j, "v", g->vdop / 100.0);
        j_num(j, "h", g->hdop / 100.0);
        close_obj(j);
    }
    if (g->clock_us) {
        open_obj(j, "clock");
        j_age(j, "age_s", g->clock_us, now);
        j_int(j, "bias_ns", g->clk_bias_ns);
        j_int(j, "drift_ns_per_s", g->clk_drift_nsps);
        j_int(j, "time_accuracy_ns", g->t_acc_ns);
        j_int(j, "freq_accuracy_ps_per_s", g->f_acc_psps);
        close_obj(j);
    }
    if (g->tp_us) {
        open_obj(j, "timepulse");
        j_age(j, "age_s", g->tp_us, now);
        j_int(j, "qerr_ps", g->qerr_ps);
        close_obj(j);
    }
    if (g->hw_us) {
        static const char *const ant[] = {"init", "unknown", "ok", "short", "open"};
        static const char *const pwr[] = {"off", "on", "unknown"};
        static const char *const jam[] = {"unknown", "ok", "warning", "critical"};
        open_obj(j, "hardware");
        j_age(j, "age_s", g->hw_us, now);
        j_str(j, "antenna", g->ant_status < 5 ? ant[g->ant_status] : "unknown");
        j_str(j, "antenna_power", g->ant_power < 3 ? pwr[g->ant_power] : "unknown");
        j_str(j, "jamming", jam[g->jam_state & 3]);
        j_int(j, "jamming_indicator", g->jam_ind);
        j_int(j, "noise_per_ms", g->noise_per_ms);
        j_int(j, "agc", g->agc_cnt);
        close_obj(j);
    }
    if (g->svin_us) {
        open_obj(j, "survey");
        j_age(j, "age_s", g->svin_us, now);
        j_bool(j, "active", g->svin_active);
        j_bool(j, "valid", g->svin_valid);
        j_int(j, "duration_s", g->svin_dur_s);
        j_int(j, "observations", g->svin_obs);
        j_int(j, "mean_variance_mm2", g->svin_mean_var_mm2);
        j_num(j, "accuracy_m", sqrt((double)g->svin_mean_var_mm2) / 1000);
        close_obj(j);
    }
    if (g->tmode_us) {
        static const char *const mode[] = {"disabled", "survey-in", "fixed"};
        open_obj(j, "timing_mode");
        j_age(j, "age_s", g->tmode_us, now);
        j_str(j, "mode", g->tmode < 3 ? mode[g->tmode] : "unknown");
        j_int(j, "fixed_accuracy_mm", g->tmode_fixed_acc_mm);
        j_int(j, "survey_min_duration_s", g->tmode_svin_min_dur_s);
        j_int(j, "survey_accuracy_limit_mm", g->tmode_svin_acc_limit_mm);
        close_obj(j);
    }
    if (g->cfg_ack_us) {
        open_obj(j, "last_config");
        j_age(j, "age_s", g->cfg_ack_us, now);
        j_int(j, "id", g->cfg_ack_id);
        j_bool(j, "acknowledged", g->cfg_acked);
        close_obj(j);
    }
    if (g->ls_us) {
        open_obj(j, "leap");
        j_age(j, "age_s", g->ls_us, now);
        j_bool(j, "valid", g->ls_valid);
        j_int(j, "current", g->ls_current);
        j_bool(j, "event_valid", g->ls_event_valid);
        j_int(j, "change", g->ls_change);
        j_int(j, "time_to_event_s", g->ls_time_to_event_s);
        close_obj(j);
    }

    j_age(j, "satellites_age_s", g->sat_us, now);
    open_arr(j, "satellites");
    for (int i = 0; i < g->num_sats; i++) {
        const tt_sat_t *s = &g->sats[i];
        open_obj(j, NULL);
        j_str(j, "gnss", gnss_name(s->gnss));
        j_int(j, "sv", s->sv);
        j_int(j, "cno", s->cno);
        if (s->elev >= -90 && s->elev <= 90) {
            j_int(j, "elev", s->elev);
            j_int(j, "azim", s->azim);
        }
        j_bool(j, "used", TT_SAT_USED(s->flags));
        j_int(j, "quality", TT_SAT_QUALITY(s->flags));
        j_int(j, "health", TT_SAT_HEALTH(s->flags));
        j_num(j, "pr_res_m", s->pr_res_dm / 10.0);
        close_obj(j);
    }
    close_arr(j);
    close_obj(j);
}

static void ntp(json_t *j, const tt_ntp_client_t *c, int n, int64_t now)
{
    open_obj(j, "ntp");
    j_int(j, "requests", g_tt.ntp_requests);
    j_int(j, "replies", g_tt.ntp_replies);
    j_int(j, "dropped_unsynced", g_tt.ntp_dropped_unsynced);
    j_int(j, "malformed", g_tt.ntp_malformed);
    j_int(j, "max_clients", TT_NTP_MAX_CLIENTS);
    open_arr(j, "clients");
    for (int i = 0; i < n; i++) {
        char addr[INET6_ADDRSTRLEN];
        if (!inet_ntop(c[i].family, c[i].addr, addr, sizeof(addr))) {
            continue;
        }
        open_obj(j, NULL);
        j_str(j, "addr", addr);
        j_int(j, "version", c[i].version);
        j_int(j, "poll", c[i].poll);
        j_int(j, "requests", c[i].requests);
        j_int(j, "dropped", c[i].dropped);
        j_age(j, "first_s", c[i].first_us, now);
        j_age(j, "last_s", c[i].last_us, now);
        close_obj(j);
    }
    close_arr(j);
    close_obj(j);
}

/* linuxptp's notation: aabbcc.fffe.ddeeff */
static void fmt_identity(char *out, const uint8_t *id)
{
    sprintf(out, "%02x%02x%02x.%02x%02x.%02x%02x%02x", id[0], id[1], id[2], id[3], id[4], id[5], id[6], id[7]);
}

static void ptp_counts(json_t *j, const char *k, const uint32_t *v)
{
    open_obj(j, k);
    j_int(j, "sync", v[TT_PTP_SYNC]);
    j_int(j, "delay_req", v[TT_PTP_DELAY_REQ]);
    j_int(j, "follow_up", v[TT_PTP_FOLLOW_UP]);
    j_int(j, "delay_resp", v[TT_PTP_DELAY_RESP]);
    j_int(j, "announce", v[TT_PTP_ANNOUNCE]);
    close_obj(j);
}

static void ptp(json_t *j, const tt_ptp_peer_t *p, int n, const tt_ptp_counters_t *c, int64_t now)
{
    open_obj(j, "ptp");
    j_bool(j, "running", g_tt.ptp_running);
#if CONFIG_TT_PTP_ENABLE
    j_int(j, "domain", CONFIG_NETUTILS_PTPD_DOMAIN);
    j_int(j, "priority1", CONFIG_NETUTILS_PTPD_PRIORITY1);
    j_int(j, "priority2", CONFIG_NETUTILS_PTPD_PRIORITY2);
    j_int(j, "clock_class", CONFIG_NETUTILS_PTPD_CLASS);
    j_int(j, "clock_accuracy", CONFIG_NETUTILS_PTPD_ACCURACY);
    j_int(j, "time_source", CONFIG_NETUTILS_PTPD_CLOCKSOURCE);
    j_int(j, "sync_interval_ms", CONFIG_NETUTILS_PTPD_SYNC_INTERVAL_MSEC);
    j_int(j, "announce_interval_ms", CONFIG_NETUTILS_PTPD_ANNOUNCE_INTERVAL_MSEC);
#endif
    j_int(j, "utc_offset", CONFIG_TT_UTC_TAI_OFFSET);
    j_int(j, "vlan", CONFIG_TT_VLAN_ID);
    ptp_counts(j, "tx", c->tx);
    ptp_counts(j, "rx", c->rx);
    j_int(j, "tx_errors", c->tx_errors);
    j_int(j, "restarts", c->restarts);
    j_int(j, "max_peers", TT_PTP_MAX_PEERS);
    for (int pass = 0; pass < 2; pass++) {
        const bool master = pass == 1;
        open_arr(j, master ? "masters" : "clients");
        for (int i = 0; i < n; i++) {
            if (p[i].master != master) {
                continue;
            }
            char id[24];
            fmt_identity(id, p[i].identity);
            open_obj(j, NULL);
            j_str(j, "identity", id);
            j_int(j, "port", p[i].port);
            j_int(j, master ? "announces" : "delay_reqs", p[i].messages);
            j_age(j, "last_s", p[i].last_us, now);
            close_obj(j);
        }
        close_arr(j);
    }
    close_obj(j);
}

/* Everything the snapshot needs, on the heap: about 5 KiB. */
typedef struct {
    json_t j;
    tt_gnss_t gnss;
    tt_sources_t src;
    tt_ntp_client_t ntp[TT_NTP_MAX_CLIENTS];
    tt_ptp_peer_t peers[TT_PTP_MAX_PEERS];
    tt_ptp_counters_t ptp;
} snapshot_t;

static esp_err_t status_get(httpd_req_t *req)
{
    snapshot_t *s = calloc(1, sizeof(*s));
    if (!s) {
        return httpd_resp_send_500(req);
    }
    tt_gps_snapshot(&s->gnss);
    tt_pps_sources(&s->src);
    int n_ntp = tt_ntp_clients(s->ntp, TT_NTP_MAX_CLIENTS);
    int n_peers = tt_ptp_peers(s->peers, TT_PTP_MAX_PEERS, &s->ptp);
    const tt_status_t st = g_tt;
    const int64_t now = esp_timer_get_time();

    json_t *j = &s->j;
    j->req = req;
    httpd_resp_set_type(req, "application/json");
    httpd_resp_set_hdr(req, "Cache-Control", "no-store");

    open_obj(j, NULL);
    j_str(j, "version", esp_app_get_description()->version);
    j_num(j, "uptime_s", now / 1e6);

    open_obj(j, "clock");
    j_bool(j, "locked", st.locked);
    j_bool(j, "pps_present", st.pps_present);
    j_int(j, "offset_ns", st.last_offset_ns);
    j_int(j, "freq_ppb", st.freq_ppb);
    j_num(j, "drift_ppb", s->src.drift_ppb);
    j_int(j, "good_samples", s->src.good_samples);
    j_int(j, "lock_samples", CONFIG_TT_LOCK_COUNT);
    j_int(j, "lock_threshold_ns", CONFIG_TT_LOCK_THRESHOLD_NS);
    j_int(j, "steps", st.clock_steps);
    j_int(j, "pps_edges", st.pps_edges);
    j_int(j, "pps_matched", st.pps_matched);
    j_int(j, "phc_pps_edges", st.phc_pps_edges);
    j_int(j, "pps_qerr_applied", st.pps_qerr_applied);
    j_int(j, "utc_tai_offset", CONFIG_TT_UTC_TAI_OFFSET);
    close_obj(j);

    /* PPS: the PHC's offset at each edge. PPS_raw: the same before the qErr
     * correction. NMEA: how long after the edge the RMC labelling it arrived. */
    open_arr(j, "sources");
    source(j, "PPS", &s->src.pps, now);
    source(j, "PPS_raw", &s->src.pps_raw, now);
    source(j, "NMEA", &s->src.nmea, now);
    close_arr(j);

    open_arr(j, "history_ns");
    for (int i = 0; i < s->src.history_len; i++) {
        key(j, NULL);
        out(j, "%" PRId32, s->src.history_ns[i]);
    }
    close_arr(j);

    gnss(j, &s->gnss, now);
    ntp(j, s->ntp, n_ntp, now);
    ptp(j, s->peers, n_peers, &s->ptp, now);
    close_obj(j);
    out(j, "\n");

    flush(j);
    esp_err_t err = j->err;
    if (err == ESP_OK) {
        err = httpd_resp_send_chunk(req, NULL, 0);
    }
    free(s);
    return err;
}

void tt_status_register(httpd_handle_t server)
{
    const httpd_uri_t uri = {.uri = "/status", .method = HTTP_GET, .handler = status_get};
    httpd_register_uri_handler(server, &uri);
}
