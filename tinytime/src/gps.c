/*
 * u-blox receiver over I2C (DDC). Takes the time of day from NMEA RMC and fix
 * quality from GGA, and can send UBX commands (tt_gps_send_ubx).
 *
 * After each RMC it polls the receiver's UBX detail for /status: satellites
 * (NAV-SAT), DOP, clock accuracy and the PPS quantization error every second,
 * antenna and jamming (MON-HW), survey-in (TIM-SVIN) and leap seconds
 * (NAV-TIMELS) less often. Nothing in the timing path depends on the replies.
 *
 * The receiver must emit RMC once per second, after the PPS edge it labels
 * (u-blox does this by default). Receiver setup (stationary model, survey-in,
 * baud rate) is done once with u-center or ubxtool and saved to its flash,
 * the same way as for ntpi. At startup the receiver's UART1 is switched off
 * in RAM (CONFIG_TT_GPS_DISABLE_UART), since on the Waveshare board it shares
 * lines with the console.
 */
#include <stdlib.h>
#include <string.h>

#include "driver/i2c_master.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "gps";

#define LINE_MAX_LEN 128
#define MAX_FIELDS 24

/* Set when an RMC arrives: the receiver has just sent its epoch, so poll the
 * UBX detail for it. */
static bool s_poll_due;

/* Days since 1970-01-01 for a proleptic Gregorian date (Howard Hinnant). */
static int64_t days_from_civil(int y, unsigned m, unsigned d)
{
    y -= m <= 2;
    const int era = (y >= 0 ? y : y - 399) / 400;
    const unsigned yoe = (unsigned)(y - era * 400);
    const unsigned doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1;
    const unsigned doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    return (int64_t)era * 146097 + (int64_t)doe - 719468;
}

static int hexval(char c)
{
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    return -1;
}

/* Verifies and strips "*hh". Returns false on a bad or missing checksum. */
static bool nmea_checksum_ok(char *line)
{
    char *star = strrchr(line, '*');
    if (line[0] != '$' || !star || strlen(star) < 3) {
        return false;
    }
    uint8_t sum = 0;
    for (const char *p = line + 1; p < star; p++) {
        sum ^= (uint8_t)*p;
    }
    int hi = hexval(star[1]), lo = hexval(star[2]);
    if (hi < 0 || lo < 0 || sum != (uint8_t)(hi << 4 | lo)) {
        return false;
    }
    *star = '\0';
    return true;
}

/* Splits in place on ','. Empty fields stay as "". */
static int split_fields(char *line, char **fields)
{
    int n = 0;
    fields[n++] = line;
    for (char *p = line; *p && n < MAX_FIELDS; p++) {
        if (*p == ',') {
            *p = '\0';
            fields[n++] = p + 1;
        }
    }
    return n;
}

static int two_digits(const char *s)
{
    return (s[0] - '0') * 10 + (s[1] - '0');
}

static void handle_rmc(char **f, int n, int64_t rx_us)
{
    /* $xxRMC,hhmmss.ss,A,lat,N,lon,E,sog,cog,ddmmyy,... */
    if (n < 10 || strlen(f[1]) < 6 || strlen(f[9]) != 6) {
        g_tt.gps_fix = false;
        return;
    }
    g_tt.gps_fix = f[2][0] == 'A';
    if (!g_tt.gps_fix) {
        return;
    }
    int hh = two_digits(f[1]), mm = two_digits(f[1] + 2), ss = two_digits(f[1] + 4);
    int dd = two_digits(f[9]), mo = two_digits(f[9] + 2), yy = two_digits(f[9] + 4);
    /* RMC fractional seconds should be .00 when the receiver is aligned to PPS. */
    const char *dot = strchr(f[1], '.');
    if (dot && atoi(dot + 1) != 0) {
        ESP_LOGW(TAG, "RMC time %s is not on a whole second, ignoring", f[1]);
        return;
    }
    if (hh > 23 || mm > 59 || ss > 60 || dd < 1 || dd > 31 || mo < 1 || mo > 12) {
        return;
    }
    int64_t utc = days_from_civil(2000 + yy, mo, dd) * 86400 + hh * 3600 + mm * 60 + ss;
    g_tt.rmc_valid++;
    tt_pps_on_rmc(utc, rx_us);
}

static void handle_gga(char **f, int n)
{
    /* $xxGGA,time,lat,N,lon,E,quality,numsv,hdop,... */
    if (n < 9) {
        return;
    }
    g_tt.gps_fix_quality = atoi(f[6]);
    g_tt.gps_satellites = atoi(f[7]);
    g_tt.gps_hdop = strtof(f[8], NULL);
}

static void handle_line(char *line, int64_t rx_us)
{
    g_tt.nmea_lines++;
    if (!nmea_checksum_ok(line)) {
        g_tt.nmea_bad_checksum++;
        return;
    }
    char *f[MAX_FIELDS];
    int n = split_fields(line, f);
    /* f[0] is "$GPRMC", "$GNRMC", ... Match on the sentence type only. */
    if (strlen(f[0]) != 6) {
        return;
    }
    const char *type = f[0] + 3;
    if (strcmp(type, "RMC") == 0) {
        s_poll_due = true;
        handle_rmc(f, n, rx_us);
    } else if (strcmp(type, "GGA") == 0) {
        handle_gga(f, n);
    }
}

/* ---- u-blox DDC (I2C) transport ---- */

#define DDC_REG_AVAIL 0xFD /* 0xFD/0xFE: bytes waiting, big endian */
#define DDC_REG_STREAM 0xFF
#define DDC_POLL_MS 20
#define DDC_TIMEOUT_MS 50

static i2c_master_dev_handle_t s_dev;
static SemaphoreHandle_t s_i2c_lock;

static esp_err_t ddc_read(uint8_t reg, uint8_t *buf, size_t len)
{
    xSemaphoreTake(s_i2c_lock, portMAX_DELAY);
    esp_err_t err = i2c_master_transmit_receive(s_dev, &reg, 1, buf, len, DDC_TIMEOUT_MS);
    xSemaphoreGive(s_i2c_lock);
    return err;
}

esp_err_t tt_gps_send_ubx(uint8_t cls, uint8_t id, const void *payload, uint16_t len)
{
    uint8_t frame[6 + 256 + 2];
    if (len > 256 || !s_dev) {
        return ESP_ERR_INVALID_ARG;
    }
    frame[0] = 0xB5;
    frame[1] = 0x62;
    frame[2] = cls;
    frame[3] = id;
    frame[4] = len & 0xFF;
    frame[5] = len >> 8;
    if (len) {
        memcpy(frame + 6, payload, len);
    }
    uint8_t ck_a = 0, ck_b = 0;
    for (int i = 2; i < 6 + len; i++) {
        ck_a += frame[i];
        ck_b += ck_a;
    }
    frame[6 + len] = ck_a;
    frame[7 + len] = ck_b;
    /* A DDC write of more than one byte is a message; no register address. */
    xSemaphoreTake(s_i2c_lock, portMAX_DELAY);
    esp_err_t err = i2c_master_transmit(s_dev, frame, 8 + len, DDC_TIMEOUT_MS);
    xSemaphoreGive(s_i2c_lock);
    return err;
}

/* UBX frame parser. NAV-SAT is the largest reply: 8 + 12 bytes per satellite. */
static struct {
    uint8_t state, cls, id, ck_a, ck_b;
    uint16_t len, pos;
    uint8_t payload[8 + 12 * TT_MAX_SATS];
} s_ubx;

/* The last few UBX-TIM-TP replies, for matching qErr to the pulse it
 * describes. Guarded by s_gnss_lock. */
enum { TP_BASE_GPS = 0, TP_BASE_GLONASS = 1, TP_BASE_BEIDOU = 2, TP_BASE_GALILEO = 3, TP_BASE_UTC = 0x10 };
#define TP_RECORDS 4

typedef struct {
    bool valid;
    uint8_t time_base; /* TP_BASE_* */
    uint32_t tow_ms;   /* the pulse's time of week */
    int32_t qerr_ps;
} tp_record_t;

static tp_record_t s_tp[TP_RECORDS];
static unsigned s_tp_next;

/* Receiver detail, written by gps_task, copied out by tt_gps_snapshot(). */
static tt_gnss_t s_gnss;
static SemaphoreHandle_t s_gnss_lock;

#define UBX_NAV 0x01
#define UBX_ACK 0x05
#define UBX_CFG 0x06
#define UBX_MON 0x0A
#define UBX_TIM 0x0D
#define NAV_DOP 0x04
#define NAV_CLOCK 0x22
#define NAV_TIMELS 0x26
#define NAV_SAT 0x35
#define MON_HW 0x09
#define TIM_TP 0x01
#define TIM_SVIN 0x04
#define CFG_TMODE2 0x3D

static uint16_t u16le(const uint8_t *p) { return p[0] | p[1] << 8; }
static uint32_t u32le(const uint8_t *p) { return p[0] | p[1] << 8 | p[2] << 16 | (uint32_t)p[3] << 24; }

static void handle_ubx(uint8_t cls, uint8_t id, const uint8_t *p, uint16_t len)
{
    if (cls == UBX_ACK && len >= 2) {
        /* Configuration is worth logging. A NAK for a poll only means the
         * receiver lacks that message. */
        esp_log_level_t lvl = p[0] == UBX_CFG ? ESP_LOG_INFO : ESP_LOG_DEBUG;
        ESP_LOG_LEVEL_LOCAL(lvl, TAG, "UBX %s for %02x-%02x", id == 0x01 ? "ACK" : "NAK", p[0], p[1]);
        /* Polls of CFG messages are acknowledged too; keep the answer to a
         * command for the control panel. */
        if (p[0] == UBX_CFG && p[1] != CFG_TMODE2) {
            xSemaphoreTake(s_gnss_lock, portMAX_DELAY);
            s_gnss.cfg_ack_id = p[1];
            s_gnss.cfg_acked = id == 0x01;
            s_gnss.cfg_ack_us = esp_timer_get_time();
            xSemaphoreGive(s_gnss_lock);
        }
        return;
    }
    const int64_t now = esp_timer_get_time();
    tt_gnss_t *g = &s_gnss;
    xSemaphoreTake(s_gnss_lock, portMAX_DELAY);
    if (cls == UBX_NAV && id == NAV_SAT && len >= 8) {
        int n = p[5];
        if (n > TT_MAX_SATS) n = TT_MAX_SATS;
        if (len < 8 + 12 * n) n = (len - 8) / 12;
        for (int i = 0; i < n; i++) {
            const uint8_t *s = p + 8 + 12 * i;
            g->sats[i] = (tt_sat_t){
                .gnss = s[0],
                .sv = s[1],
                .cno = s[2],
                .elev = (int8_t)s[3],
                .azim = (int16_t)u16le(s + 4),
                .pr_res_dm = (int16_t)u16le(s + 6),
                .flags = u32le(s + 8),
            };
        }
        g->num_sats = n;
        g->sat_us = now;
    } else if (cls == UBX_NAV && id == NAV_DOP && len >= 18) {
        g->gdop = u16le(p + 4);
        g->pdop = u16le(p + 6);
        g->tdop = u16le(p + 8);
        g->vdop = u16le(p + 10);
        g->hdop = u16le(p + 12);
        g->dop_us = now;
    } else if (cls == UBX_NAV && id == NAV_CLOCK && len >= 20) {
        g->clk_bias_ns = (int32_t)u32le(p + 4);
        g->clk_drift_nsps = (int32_t)u32le(p + 8);
        g->t_acc_ns = u32le(p + 12);
        g->f_acc_psps = u32le(p + 16);
        g->clock_us = now;
    } else if (cls == UBX_NAV && id == NAV_TIMELS && len >= 24) {
        g->ls_current = (int8_t)p[9];
        g->ls_change = (int8_t)p[11];
        g->ls_time_to_event_s = (int32_t)u32le(p + 12);
        g->ls_valid = p[23] & 1;
        g->ls_event_valid = (p[23] >> 1) & 1;
        g->ls_us = now;
    } else if (cls == UBX_TIM && id == TIM_TP && len >= 16) {
        g->qerr_ps = (int32_t)u32le(p + 8);
        g->tp_us = now;
        const uint8_t flags = p[14];
        tp_record_t *r = &s_tp[s_tp_next++ % TP_RECORDS];
        r->tow_ms = u32le(p + 0);
        r->qerr_ps = g->qerr_ps;
        /* flags.timeBase: 0 GNSS (refInfo.timeRefGnss says which), 1 UTC */
        r->time_base = flags & 1 ? TP_BASE_UTC : p[15] & 0x0F;
        r->valid = !(flags & 0x10); /* flags.qErrInvalid */
    } else if (cls == UBX_CFG && id == CFG_TMODE2 && len >= 28) {
        g->tmode = p[0];
        g->tmode_fixed_acc_mm = u32le(p + 16);
        g->tmode_svin_min_dur_s = u32le(p + 20);
        g->tmode_svin_acc_limit_mm = u32le(p + 24);
        g->tmode_us = now;
    } else if (cls == UBX_TIM && id == TIM_SVIN && len >= 28) {
        g->svin_dur_s = u32le(p + 0);
        for (int i = 0; i < 3; i++) {
            g->svin_mean_cm[i] = (int32_t)u32le(p + 4 + 4 * i);
        }
        g->svin_mean_var_mm2 = u32le(p + 16);
        g->svin_obs = u32le(p + 20);
        g->svin_valid = p[24];
        g->svin_active = p[25];
        g->svin_us = now;
    } else if (cls == UBX_MON && id == MON_HW && len >= 60) {
        g->noise_per_ms = u16le(p + 16);
        g->agc_cnt = u16le(p + 18);
        g->ant_status = p[20];
        g->ant_power = p[21];
        g->jam_state = (p[22] >> 2) & 3;
        g->jam_ind = p[45];
        g->hw_us = now;
    }
    xSemaphoreGive(s_gnss_lock);
}

void tt_gps_snapshot(tt_gnss_t *out)
{
    if (!s_gnss_lock) {
        memset(out, 0, sizeof(*out));
        return;
    }
    xSemaphoreTake(s_gnss_lock, portMAX_DELAY);
    *out = s_gnss;
    xSemaphoreGive(s_gnss_lock);
}

/* Seconds into the week of the time pulse at a UTC second, in the
 * receiver's time base. Every week here starts on a Sunday at 00:00. */
static uint32_t week_seconds(int64_t utc_sec, int time_base, int gps_utc)
{
    int64_t t = utc_sec - 315964800; /* GPS epoch, 1980-01-06 */
    switch (time_base) {
    case TP_BASE_GPS:
    case TP_BASE_GALILEO: t += gps_utc; break;
    case TP_BASE_BEIDOU: t += gps_utc - 14; break;
    case TP_BASE_GLONASS: t += 3 * 3600; break; /* UTC(SU) */
    default: break; /* UTC */
    }
    return (uint32_t)(((t % 604800) + 604800) % 604800);
}

bool tt_gps_qerr(int64_t utc_sec, int32_t *qerr_ps)
{
    if (!s_gnss_lock) {
        return false;
    }
    bool ok = false;
    xSemaphoreTake(s_gnss_lock, portMAX_DELAY);
    const int gps_utc = s_gnss.ls_valid ? s_gnss.ls_current : CONFIG_TT_UTC_TAI_OFFSET - 19;
    /* TIM-TP describes the next pulse, but a polled one only comes with the
     * receiver's next output, after that pulse may already have gone out:
     * match by the pulse's time of week, not by arrival. The M8T's tick is
     * about 21 ns; anything far beyond that is not a quantization error. */
    for (int i = 0; i < TP_RECORDS; i++) {
        const tp_record_t *r = &s_tp[i];
        if (r->valid && r->tow_ms == week_seconds(utc_sec, r->time_base, gps_utc) * 1000 &&
            llabs(r->qerr_ps) <= 50000) {
            *qerr_ps = r->qerr_ps;
            ok = true;
            break;
        }
    }
    xSemaphoreGive(s_gnss_lock);
    return ok;
}

static void poll_detail(void)
{
    static uint32_t round;
    tt_gps_send_ubx(UBX_NAV, NAV_SAT, NULL, 0);
    tt_gps_send_ubx(UBX_NAV, NAV_DOP, NULL, 0);
    tt_gps_send_ubx(UBX_NAV, NAV_CLOCK, NULL, 0);
    tt_gps_send_ubx(UBX_TIM, TIM_TP, NULL, 0);
    xSemaphoreTake(s_gnss_lock, portMAX_DELAY);
    const bool surveying = s_gnss.svin_active;
    xSemaphoreGive(s_gnss_lock);
    /* Survey progress every second while one runs, for the control panel. */
    if (surveying) {
        tt_gps_send_ubx(UBX_TIM, TIM_SVIN, NULL, 0);
    }
    switch (round++ % 10) {
    case 0:
        tt_gps_send_ubx(UBX_MON, MON_HW, NULL, 0);
        break;
    case 3:
        if (!surveying) {
            tt_gps_send_ubx(UBX_TIM, TIM_SVIN, NULL, 0);
        }
        break;
    case 6:
        tt_gps_send_ubx(UBX_NAV, NAV_TIMELS, NULL, 0);
        break;
    case 8:
        tt_gps_send_ubx(UBX_CFG, CFG_TMODE2, NULL, 0);
        break;
    }
}

/* Returns true while the byte belongs to a UBX frame. */
static bool ubx_feed(uint8_t c)
{
    switch (s_ubx.state) {
    case 0:
        if (c == 0xB5) s_ubx.state = 1;
        return c == 0xB5;
    case 1:
        s_ubx.state = c == 0x62 ? 2 : 0;
        return true;
    case 2:
        s_ubx.cls = c;
        s_ubx.ck_a = c;
        s_ubx.ck_b = c;
        s_ubx.state = 3;
        return true;
    }
    if (s_ubx.state < 7) {
        s_ubx.ck_a += c;
        s_ubx.ck_b += s_ubx.ck_a;
    }
    switch (s_ubx.state) {
    case 3:
        s_ubx.id = c;
        s_ubx.state = 4;
        break;
    case 4:
        s_ubx.len = c;
        s_ubx.state = 5;
        break;
    case 5:
        s_ubx.len |= c << 8;
        s_ubx.pos = 0;
        s_ubx.state = s_ubx.len ? 6 : 7;
        break;
    case 6:
        if (s_ubx.pos < sizeof(s_ubx.payload)) {
            s_ubx.payload[s_ubx.pos] = c;
        }
        if (++s_ubx.pos == s_ubx.len) {
            s_ubx.state = 7;
        }
        break;
    case 7:
        s_ubx.state = c == s_ubx.ck_a ? 8 : 0;
        break;
    case 8:
        s_ubx.state = 0;
        if (c == s_ubx.ck_b && s_ubx.len <= sizeof(s_ubx.payload)) {
            handle_ubx(s_ubx.cls, s_ubx.id, s_ubx.payload, s_ubx.len);
        }
        break;
    }
    return true;
}

static void gps_task(void *arg)
{
    char line[LINE_MAX_LEN];
    size_t len = 0;
    int64_t line_start_us = 0;
    uint8_t buf[256];
    int64_t last_poll_us = 0;

    for (;;) {
        /* Poll after each RMC, or every 2 s when none arrive. */
        const int64_t t = esp_timer_get_time();
        if (s_poll_due || t - last_poll_us > 2000 * 1000) {
            s_poll_due = false;
            last_poll_us = t;
            poll_detail();
        }

        uint8_t avail_be[2];
        if (ddc_read(DDC_REG_AVAIL, avail_be, 2) != ESP_OK) {
            g_tt.gps_i2c_errors++;
            vTaskDelay(pdMS_TO_TICKS(DDC_POLL_MS));
            continue;
        }
        size_t avail = avail_be[0] << 8 | avail_be[1];
        if (avail == 0 || avail == 0xFFFF) {
            vTaskDelay(pdMS_TO_TICKS(DDC_POLL_MS));
            continue;
        }
        size_t got = avail < sizeof(buf) ? avail : sizeof(buf);
        if (ddc_read(DDC_REG_STREAM, buf, got) != ESP_OK) {
            g_tt.gps_i2c_errors++;
            continue;
        }
        int64_t now_us = esp_timer_get_time();
        for (size_t i = 0; i < got; i++) {
            if (ubx_feed(buf[i])) {
                continue;
            }
            char c = (char)buf[i];
            if (c == '$') {
                len = 0;
                line_start_us = now_us;
            }
            if (c == '\r' || c == '\n') {
                if (len > 0) {
                    line[len] = '\0';
                    handle_line(line, line_start_us);
                    len = 0;
                }
                continue;
            }
            if (len < sizeof(line) - 1) {
                line[len++] = c;
            } else {
                len = 0; /* overlong, drop */
            }
        }
        /* More may be waiting; loop again without sleeping. */
    }
}

static void disable_uart_port(void)
{
    /* UBX-CFG-PRT for UART1: 8N1 at 115200, no input or output protocols. */
    uint8_t p[20] = {0};
    p[0] = 1;                                     /* portID: UART1 */
    const uint32_t mode = 0x000008C0, baud = 115200;
    memcpy(p + 4, &mode, 4);
    memcpy(p + 8, &baud, 4);
    /* inProtoMask (12) and outProtoMask (14) stay 0. */
    esp_err_t err = tt_gps_send_ubx(0x06, 0x00, p, sizeof(p));
    if (err != ESP_OK) {
        ESP_LOGW(TAG, "CFG-PRT UART1 write failed: %s", esp_err_to_name(err));
    }
}

void tt_gps_start(void)
{
    s_i2c_lock = xSemaphoreCreateMutex();
    s_gnss_lock = xSemaphoreCreateMutex();
    const i2c_master_bus_config_t bus_cfg = {
        .i2c_port = CONFIG_TT_GPS_I2C_PORT,
        .sda_io_num = CONFIG_TT_GPS_I2C_SDA_GPIO,
        .scl_io_num = CONFIG_TT_GPS_I2C_SCL_GPIO,
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .glitch_ignore_cnt = 7,
        .flags.enable_internal_pullup = true,
    };
    i2c_master_bus_handle_t bus;
    ESP_ERROR_CHECK(i2c_new_master_bus(&bus_cfg, &bus));
    const i2c_device_config_t dev_cfg = {
        .dev_addr_length = I2C_ADDR_BIT_LEN_7,
        .device_address = CONFIG_TT_GPS_I2C_ADDR,
        .scl_speed_hz = CONFIG_TT_GPS_I2C_HZ,
    };
    ESP_ERROR_CHECK(i2c_master_bus_add_device(bus, &dev_cfg, &s_dev));
    if (i2c_master_probe(bus, CONFIG_TT_GPS_I2C_ADDR, DDC_TIMEOUT_MS) != ESP_OK) {
        ESP_LOGE(TAG, "no receiver at I2C 0x%02x", CONFIG_TT_GPS_I2C_ADDR);
    }
#if CONFIG_TT_GPS_DISABLE_UART
    disable_uart_port();
#endif
    xTaskCreate(gps_task, "gps", 4096, NULL, 10, NULL);
    ESP_LOGI(TAG, "reading u-blox DDC at 0x%02x on I2C%d (SDA %d, SCL %d)", CONFIG_TT_GPS_I2C_ADDR,
             CONFIG_TT_GPS_I2C_PORT, CONFIG_TT_GPS_I2C_SDA_GPIO, CONFIG_TT_GPS_I2C_SCL_GPIO);
}
