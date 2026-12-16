#pragma once

#include <stdbool.h>
#include <stdint.h>
#include <time.h>

#include "esp_eth.h"
#include "esp_http_server.h"
#include "esp_netif.h"

#define NS_PER_SEC 1000000000LL

/*
 * Shared status, written by one task each and read by the metrics and NTP
 * tasks. Fields are word-sized or tolerate a torn read in a stats scrape.
 */
typedef struct {
    /* gps.c */
    uint32_t nmea_lines;
    uint32_t nmea_bad_checksum;
    uint32_t rmc_valid;
    bool gps_fix;      /* RMC status A */
    int gps_fix_quality; /* GGA field 6 */
    int gps_satellites;  /* GGA field 7 */
    float gps_hdop;
    uint32_t gps_i2c_errors;

    /* pps.c */
    uint32_t pps_edges;
    uint32_t pps_matched;    /* edges labelled with an RMC time */
    uint32_t clock_steps;
    bool pps_present;
    bool locked;
    int64_t last_offset_ns;  /* PHC minus GPS at the last PPS edge */
    int64_t freq_ppb;        /* total frequency correction applied */
    int64_t last_sample_utc_sec;
    uint32_t phc_pps_edges;  /* EMAC PPS output edges captured */
    uint32_t pps_qerr_applied; /* samples corrected with the receiver's qErr */

    /* ntp_server.c */
    uint32_t ntp_requests;
    uint32_t ntp_replies;
    uint32_t ntp_dropped_unsynced;
    uint32_t ntp_malformed;
    uint32_t ntp_rx_hw;      /* replies with the EMAC's receive timestamp */
    uint32_t ntp_rx_sw;      /* replies falling back to a software one */

    /* ptp_gm.c */
    bool ptp_running;
} tt_status_t;

extern tt_status_t g_tt;

/* ---- Detail for /status (status.c), read through snapshot functions ---- */

/* u-blox gnssId */
enum { TT_GNSS_GPS = 0, TT_GNSS_SBAS = 1, TT_GNSS_GALILEO = 2, TT_GNSS_BEIDOU = 3,
       TT_GNSS_IMES = 4, TT_GNSS_QZSS = 5, TT_GNSS_GLONASS = 6, TT_GNSS_COUNT = 7 };

#define TT_MAX_SATS 72 /* the M8's channel count */

typedef struct {
    uint8_t gnss;    /* TT_GNSS_* */
    uint8_t sv;
    uint8_t cno;     /* dB-Hz, 0 when not tracked */
    int8_t elev;     /* degrees, -91 if unknown */
    int16_t azim;    /* degrees */
    int16_t pr_res_dm; /* pseudorange residual, 0.1 m */
    uint32_t flags;  /* UBX-NAV-SAT flags */
} tt_sat_t;

enum { TT_TMODE_DISABLED = 0, TT_TMODE_SURVEY_IN = 1, TT_TMODE_FIXED = 2 };

#define TT_SAT_QUALITY(f) ((f) & 0x7)
#define TT_SAT_USED(f) (((f) >> 3) & 1)
#define TT_SAT_HEALTH(f) (((f) >> 4) & 3) /* 0 unknown, 1 healthy, 2 unhealthy */

/* Receiver detail polled over UBX. Each part has the esp_timer time it was
 * last updated, 0 if never. */
typedef struct {
    int64_t sat_us;
    int num_sats;
    tt_sat_t sats[TT_MAX_SATS];

    int64_t dop_us;
    uint16_t gdop, pdop, tdop, vdop, hdop; /* 0.01 */

    int64_t clock_us;
    int32_t clk_bias_ns;
    int32_t clk_drift_nsps;
    uint32_t t_acc_ns; /* receiver's time accuracy estimate */
    uint32_t f_acc_psps;

    int64_t tp_us;
    int32_t qerr_ps; /* quantization error of the next PPS edge */

    int64_t hw_us;
    uint8_t ant_status; /* 0 init, 1 unknown, 2 ok, 3 short, 4 open */
    uint8_t ant_power;  /* 0 off, 1 on, 2 unknown */
    uint8_t jam_state;  /* 0 unknown, 1 ok, 2 warning, 3 critical */
    uint8_t jam_ind;    /* CW jamming indicator, 0-255 */
    uint16_t noise_per_ms;
    uint16_t agc_cnt;   /* 0-8191 */

    int64_t svin_us;
    bool svin_active, svin_valid;
    uint32_t svin_dur_s;
    uint32_t svin_obs;
    uint32_t svin_mean_var_mm2;
    int32_t svin_mean_cm[3]; /* ECEF X, Y, Z of the surveyed position */

    /* UBX-CFG-TMODE2: the receiver's timing mode */
    int64_t tmode_us;
    uint8_t tmode;          /* TT_TMODE_* */
    uint32_t tmode_fixed_acc_mm;
    uint32_t tmode_svin_min_dur_s;
    uint32_t tmode_svin_acc_limit_mm;

    /* The receiver's answer to the last UBX-CFG message sent */
    int64_t cfg_ack_us;
    uint8_t cfg_ack_id;     /* CFG message ID */
    bool cfg_acked;         /* ACK, else NAK */

    int64_t ls_us;
    bool ls_valid, ls_event_valid;
    int8_t ls_current;
    int8_t ls_change;
    int32_t ls_time_to_event_s;
} tt_gnss_t;

/* A reference clock as chrony's `sources` and `sourcestats` would show it. */
#define TT_HISTORY 64

typedef struct {
    uint8_t reach;      /* last 8 seconds, newest in bit 0 */
    int64_t last_us;    /* esp_timer time of the last sample, 0 if none */
    int samples;        /* in the window below */
    int64_t last_ns;
    double mean_ns, stddev_ns, rms_ns;
    int64_t min_ns, max_ns;
} tt_source_stats_t;

typedef struct {
    tt_source_stats_t pps;     /* PHC offset at each PPS edge */
    tt_source_stats_t pps_raw; /* the same, without the qErr correction */
    tt_source_stats_t nmea;    /* RMC arrival after the PPS edge it labels */
    int history_len;
    int32_t history_ns[TT_HISTORY]; /* PPS offsets, oldest first */
    double drift_ppb;          /* servo integral term */
    int good_samples;
} tt_sources_t;

#define TT_NTP_MAX_CLIENTS 64

typedef struct {
    uint8_t family;     /* AF_INET or AF_INET6 */
    uint8_t addr[16];
    uint8_t version;
    int8_t poll;        /* client's poll exponent */
    uint32_t requests;
    uint32_t dropped;   /* not answered while unlocked */
    int64_t first_us, last_us;
} tt_ntp_client_t;

#define TT_PTP_MAX_PEERS 32

enum { TT_PTP_SYNC, TT_PTP_DELAY_REQ, TT_PTP_FOLLOW_UP, TT_PTP_DELAY_RESP, TT_PTP_ANNOUNCE, TT_PTP_MSG_COUNT };

typedef struct {
    uint8_t identity[8];
    uint16_t port;
    bool master;        /* announces: another grandmaster */
    uint32_t messages;  /* delay requests, or announces for a master */
    int64_t last_us;
} tt_ptp_peer_t;

typedef struct {
    uint32_t tx[TT_PTP_MSG_COUNT];
    uint32_t rx[TT_PTP_MSG_COUNT];
    uint32_t tx_errors;
    uint32_t restarts;
} tt_ptp_counters_t;

/* eth.c */
esp_err_t tt_eth_start(esp_eth_handle_t *out_eth, esp_netif_t **out_netif);
esp_err_t tt_eth_wait_link(uint32_t timeout_ms);
/* Call once the PTP clock is initialized. */
esp_err_t tt_eth_ptp_clock_ready(void);
/* PTP clock time (TAI) at which the EMAC received the NTP request from addr
 * (4 or 16 bytes) and port (network order) whose transmit timestamp is xmt.
 * Each request is returned once. False if it was not recorded. */
bool tt_eth_ntp_rx_time(int family, const void *addr, uint16_t port, const uint8_t xmt[8], struct timespec *tai);
#define TT_ETH_IF_KEY "ETH_DEF"
#define TT_ETH_VLAN_IF_KEY "ETH_VLAN"

/* gps.c */
void tt_gps_start(void);
/* Sends a UBX frame to the receiver. Payload at most 256 bytes. */
esp_err_t tt_gps_send_ubx(uint8_t cls, uint8_t id, const void *payload, uint16_t len);
void tt_gps_snapshot(tt_gnss_t *out);
/* The receiver's quantization error for the PPS edge at utc_sec, if a
 * recent UBX-TIM-TP reported a valid one for it. */
bool tt_gps_qerr(int64_t utc_sec, int32_t *qerr_ps);

/* pps.c */
esp_err_t tt_pps_start(esp_eth_handle_t eth);
/* Called by gps.c for every valid RMC sentence. rx_us is esp_timer time. */
void tt_pps_on_rmc(int64_t utc_sec, int64_t rx_us);
/* Current UTC from the disciplined PTP clock. Returns false if not locked. */
bool tt_time_now_utc(struct timespec *out);
void tt_pps_sources(tt_sources_t *out);

/* ntp_server.c */
void tt_ntp_start(void);
/* Copies up to max clients, most recently seen first. Returns the count. */
int tt_ntp_clients(tt_ntp_client_t *out, int max);

/* ptp_gm.c */
void tt_ptp_gm_start(void);
int tt_ptp_peers(tt_ptp_peer_t *out, int max, tt_ptp_counters_t *counters);

/* metrics.c */
void tt_metrics_start(void);

/* status.c: GET /status, JSON detail for the rack dashboard */
void tt_status_register(httpd_handle_t server);

/* ota.c */
void tt_ota_init(void);
void tt_ota_register(httpd_handle_t server);
/* Keeps a freshly updated image (cancels rollback). */
void tt_ota_mark_valid(void);
/* Checks a request signed like an OTA upload, over body. NULL if it is
 * authentic, else why not. Consumes the nonce either way. */
const char *tt_ota_check_auth(httpd_req_t *req, const void *body, size_t len);

/* control.c: GET / (control panel), POST /control */
void tt_control_register(httpd_handle_t server);
