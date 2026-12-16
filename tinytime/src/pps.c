/*
 * Disciplines the EMAC's IEEE 1588 clock (the PHC) to GPS PPS. This does the
 * job of ts2phc on ntpi.
 *
 * Measuring the offset, entirely in hardware: an MCPWM capture timer (160 MHz,
 * 6.25 ns) has two channels latching the same counter. One sees the GPS PPS.
 * The other sees the EMAC's own PPS output, which pulses when the PHC's second
 * rolls over, looped back through a spare GPIO (CONFIG_TT_PHC_PPS_GPIO, also a
 * scope test point). The difference between the two latched counts is how far
 * the PHC's second is from the GPS second. No software read of the PHC is in
 * the measurement; one is only used to tell which second the PHC edge was.
 *
 * Sawtooth correction: the receiver can only place its PPS edge on its own
 * clock's ticks, and reports the error of the next edge in UBX-TIM-TP qErr.
 * gps.c polls it after every RMC and matches it to an edge by its time of
 * week.
 *
 * Labelling the edge: the RMC sentence that follows an edge carries the UTC
 * second of that edge. An edge is used once, and only if its RMC arrives
 * within a second of it.
 *
 * The PHC runs on TAI, like a linuxptp grandmaster.
 */
#include <inttypes.h>
#include <math.h>
#include <stdlib.h>
#include <string.h>
#include <sys/time.h>
#include <sys/timex.h>

#include "driver/gpio.h"
#include "driver/mcpwm_cap.h"
#include "esp_check.h"
#include "esp_eth_clock.h"
#include "esp_eth_mac_esp.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/queue.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "pps";

#define TAI_OFFSET_NS ((int64_t)CONFIG_TT_UTC_TAI_OFFSET * NS_PER_SEC)
/* PLL_F160M, undivided. The capture timer's resolution is its source clock. */
#define CAPTURE_TIMER_HZ (160 * 1000 * 1000)
#define PPS_LOST_US (3 * 1000 * 1000)

typedef enum { EV_NONE, EV_PPS, EV_PHC, EV_RMC } ev_type_t;

typedef struct {
    ev_type_t type;
    uint32_t cap;    /* EV_PPS, EV_PHC: latched capture count */
    int64_t us;      /* esp_timer time of the edge or of the RMC line */
    int64_t utc_sec; /* EV_RMC only */
} pps_event_t;

static QueueHandle_t s_queue;
static mcpwm_cap_channel_handle_t s_gps_chan, s_phc_chan;
static uint32_t s_timer_hz;

/* Last GPS and PHC edges, owned by pps_task. The 32-bit count wraps every
 * 26.8 s, so only differences of counts within a few seconds are used. */
static struct {
    bool valid;
    bool used;
    uint32_t cap;
    int64_t us;
} s_edge, s_phc_edge;
/* esp_timer time of the last clock step. PHC edges before it are on the old
 * timeline, even if still in the queue. */
static int64_t s_step_us;

/* Servo state, owned by pps_task. */
static struct {
    bool have_clock;    /* PHC has been stepped to GPS time at least once */
    bool skip_next;     /* first sample after a step is unreliable */
    double drift_ppb;   /* integral term: estimated oscillator error */
    int64_t applied_ppb; /* total correction currently in the PHC addend */
    int good_samples;
} s_servo;

/*
 * Source statistics for /status, like chrony's sources/sourcestats: a ring of
 * the last TT_HISTORY samples and an 8-bit reach register per source, shifted
 * once a second. Written by pps_task, read through tt_pps_sources().
 */
typedef struct {
    int64_t ring[TT_HISTORY];
    int n, head;    /* head: next write */
    int64_t last_us, last_ns;
    uint8_t reach;
    bool got;       /* a sample since the last reach shift */
} source_t;

static struct {
    SemaphoreHandle_t lock;
    source_t pps, pps_raw, nmea;
    int64_t next_shift_us;
} s_src;

static void source_add(source_t *src, int64_t value_ns, int64_t now_us)
{
    src->ring[src->head] = value_ns;
    src->head = (src->head + 1) % TT_HISTORY;
    if (src->n < TT_HISTORY) {
        src->n++;
    }
    src->last_us = now_us;
    src->last_ns = value_ns;
    src->got = true;
}

static void source_reach_tick(int64_t now_us)
{
    if (s_src.next_shift_us == 0) {
        s_src.next_shift_us = now_us + 1000 * 1000;
    }
    /* A second is late by up to 1 s (the queue timeout), so the shift lags a
     * little but never skips a slot. */
    while (now_us >= s_src.next_shift_us) {
        s_src.pps.reach = s_src.pps.reach << 1 | s_src.pps.got;
        s_src.pps_raw.reach = s_src.pps.reach;
        s_src.nmea.reach = s_src.nmea.reach << 1 | s_src.nmea.got;
        s_src.pps.got = s_src.nmea.got = false;
        s_src.next_shift_us += 1000 * 1000;
    }
}

static void source_stats(const source_t *src, tt_source_stats_t *out, int32_t *history, int *history_len)
{
    *out = (tt_source_stats_t){.reach = src->reach, .last_us = src->last_us, .samples = src->n, .last_ns = src->last_ns};
    if (src->n == 0) {
        if (history_len) *history_len = 0;
        return;
    }
    double sum = 0, sumsq = 0;
    int64_t lo = INT64_MAX, hi = INT64_MIN;
    const int first = (src->head - src->n + TT_HISTORY) % TT_HISTORY;
    for (int i = 0; i < src->n; i++) {
        const int64_t v = src->ring[(first + i) % TT_HISTORY];
        sum += (double)v;
        sumsq += (double)v * (double)v;
        lo = v < lo ? v : lo;
        hi = v > hi ? v : hi;
        if (history) {
            history[i] = v > INT32_MAX ? INT32_MAX : v < INT32_MIN ? INT32_MIN : (int32_t)v;
        }
    }
    if (history_len) *history_len = src->n;
    out->mean_ns = sum / src->n;
    out->rms_ns = sqrt(sumsq / src->n);
    double var = src->n > 1 ? (sumsq - sum * sum / src->n) / (src->n - 1) : 0;
    out->stddev_ns = var > 0 ? sqrt(var) : 0;
    out->min_ns = lo;
    out->max_ns = hi;
}

void tt_pps_sources(tt_sources_t *out)
{
    memset(out, 0, sizeof(*out));
    if (!s_src.lock) {
        return;
    }
    xSemaphoreTake(s_src.lock, portMAX_DELAY);
    source_stats(&s_src.pps, &out->pps, out->history_ns, &out->history_len);
    source_stats(&s_src.pps_raw, &out->pps_raw, NULL, NULL);
    source_stats(&s_src.nmea, &out->nmea, NULL, NULL);
    out->drift_ppb = s_servo.drift_ppb;
    out->good_samples = s_servo.good_samples;
    xSemaphoreGive(s_src.lock);
}

static int64_t ts_to_ns(const struct timespec *ts)
{
    return (int64_t)ts->tv_sec * NS_PER_SEC + ts->tv_nsec;
}

static struct timespec ns_to_ts(int64_t ns)
{
    struct timespec ts = {.tv_sec = ns / NS_PER_SEC, .tv_nsec = ns % NS_PER_SEC};
    if (ts.tv_nsec < 0) {
        ts.tv_sec -= 1;
        ts.tv_nsec += NS_PER_SEC;
    }
    return ts;
}

/* The interrupts only hand the latched counts to the task. */
static bool IRAM_ATTR on_capture(mcpwm_cap_channel_handle_t chan, const mcpwm_capture_event_data_t *edata, void *arg)
{
    pps_event_t ev = {.type = (ev_type_t)(intptr_t)arg, .cap = edata->cap_value, .us = esp_timer_get_time()};
    BaseType_t woken = pdFALSE;
    xQueueSendFromISR(s_queue, &ev, &woken);
    return woken == pdTRUE;
}

void tt_pps_on_rmc(int64_t utc_sec, int64_t rx_us)
{
    pps_event_t ev = {.type = EV_RMC, .us = rx_us, .utc_sec = utc_sec};
    xQueueSend(s_queue, &ev, 0);
}

/*
 * PHC time at the GPS edge, from the PHC edge nearest to it. Returns false if
 * there is no recent PHC edge.
 */
static bool phc_at_gps_edge(int64_t *out_ns)
{
    if (!s_phc_edge.valid) {
        return false;
    }
    /* Signed: the PHC edge may come after the GPS edge. */
    const int64_t ticks = (int32_t)(s_edge.cap - s_phc_edge.cap);
    if (llabs(ticks) > (int64_t)s_timer_hz) {
        return false; /* stale */
    }
    /* Which second the PHC edge was: the PHC now, less the time since the
     * edge, rounded. Interrupt latency in the edge's esp_timer time is
     * microseconds, far below the half second this can be off. */
    struct timespec now;
    if (clock_gettime(CLOCK_PTP_SYSTEM, &now) != 0) {
        return false;
    }
    const int64_t approx_ns = ts_to_ns(&now) - (esp_timer_get_time() - s_phc_edge.us) * 1000;
    const int64_t sec_ns = (approx_ns + NS_PER_SEC / 2) / NS_PER_SEC * NS_PER_SEC;
    /* The capture clock and the PHC both come from the XTAL. The PHC runs
     * faster by its frequency correction. Once locked the edges are
     * nanoseconds apart and this term vanishes. */
    int64_t since_ns = ticks * NS_PER_SEC / (int64_t)s_timer_hz;
    since_ns += since_ns * s_servo.applied_ppb / NS_PER_SEC;
    *out_ns = sec_ns + since_ns + CONFIG_TT_PPS_EDGE_OFFSET_NS;
    return true;
}

static void set_freq(int64_t want_ppb)
{
    if (want_ppb > CONFIG_TT_SERVO_MAX_PPB) want_ppb = CONFIG_TT_SERVO_MAX_PPB;
    if (want_ppb < -CONFIG_TT_SERVO_MAX_PPB) want_ppb = -CONFIG_TT_SERVO_MAX_PPB;
    int64_t delta = want_ppb - s_servo.applied_ppb;
    if (delta == 0) {
        return;
    }
    /* ESP-IDF's ADJ_FREQUENCY is relative to the current addend, in ppb
     * (not the Linux 2^-16 ppm unit), so send only the change. */
    struct timex tx = {.modes = ADJ_FREQUENCY, .freq = (long)delta};
    if (clock_adjtime(CLOCK_PTP_SYSTEM, &tx) == 0) {
        s_servo.applied_ppb = want_ppb;
        g_tt.freq_ppb = want_ppb;
    } else {
        ESP_LOGW(TAG, "frequency adjust by %" PRId64 " ppb failed", delta);
    }
}

static void step_clock(int64_t offset_ns)
{
    struct timespec now;
    clock_gettime(CLOCK_PTP_SYSTEM, &now);
    struct timespec fixed = ns_to_ts(ts_to_ns(&now) - offset_ns);
    clock_settime(CLOCK_PTP_SYSTEM, &fixed);
    g_tt.clock_steps++;
    s_phc_edge.valid = false;
    s_step_us = esp_timer_get_time();
    s_servo.have_clock = true;
    s_servo.skip_next = true;
    s_servo.good_samples = 0;
    g_tt.locked = false;
    ESP_LOGW(TAG, "stepped PHC by %" PRId64 " ns", -offset_ns);

    /* Keep the system clock, used for log timestamps, near UTC. */
    struct timeval tv = {.tv_sec = fixed.tv_sec - CONFIG_TT_UTC_TAI_OFFSET, .tv_usec = fixed.tv_nsec / 1000};
    settimeofday(&tv, NULL);
}

/* qerr_ps: the receiver's quantization error for this edge, 0 if unknown. */
static void servo_sample(int64_t phc_edge_ns, int64_t utc_sec, int32_t qerr_ps)
{
    const int64_t target_ns = utc_sec * NS_PER_SEC + TAI_OFFSET_NS;
    const int64_t raw_ns = phc_edge_ns - target_ns;
    /* qErr is where the edge was against where it should have been. */
    const int64_t offset_ns = raw_ns + CONFIG_TT_PPS_QERR_SIGN * ((int64_t)qerr_ps / 1000);
    g_tt.last_offset_ns = offset_ns;
    g_tt.last_sample_utc_sec = utc_sec;
    g_tt.pps_matched++;

    if (!s_servo.have_clock || llabs(offset_ns) > CONFIG_TT_STEP_THRESHOLD_NS) {
        step_clock(offset_ns);
        /* Offsets from before the step say nothing about the clock now. */
        xSemaphoreTake(s_src.lock, portMAX_DELAY);
        s_src.pps.n = 0;
        s_src.pps_raw.n = 0;
        xSemaphoreGive(s_src.lock);
        return;
    }
    const int64_t now_us = esp_timer_get_time();
    xSemaphoreTake(s_src.lock, portMAX_DELAY);
    source_add(&s_src.pps, offset_ns, now_us);
    source_add(&s_src.pps_raw, raw_ns, now_us);
    xSemaphoreGive(s_src.lock);
    if (s_servo.skip_next) {
        s_servo.skip_next = false;
        return;
    }

    /* PI servo like linuxptp's, for a 1 s update interval. */
    const double kp = CONFIG_TT_SERVO_KP_MILLI / 1000.0;
    const double ki = CONFIG_TT_SERVO_KI_MILLI / 1000.0;
    s_servo.drift_ppb += ki * (double)offset_ns;
    if (s_servo.drift_ppb > CONFIG_TT_SERVO_MAX_PPB) s_servo.drift_ppb = CONFIG_TT_SERVO_MAX_PPB;
    if (s_servo.drift_ppb < -CONFIG_TT_SERVO_MAX_PPB) s_servo.drift_ppb = -CONFIG_TT_SERVO_MAX_PPB;
    set_freq((int64_t)-(kp * (double)offset_ns + s_servo.drift_ppb));

    if (llabs(offset_ns) <= CONFIG_TT_LOCK_THRESHOLD_NS) {
        if (s_servo.good_samples < CONFIG_TT_LOCK_COUNT) {
            s_servo.good_samples++;
        }
    } else {
        s_servo.good_samples = 0;
    }
    bool locked = s_servo.good_samples >= CONFIG_TT_LOCK_COUNT;
    if (locked != g_tt.locked) {
        ESP_LOGI(TAG, "%s (offset %" PRId64 " ns, freq %" PRId64 " ppb)",
                 locked ? "locked" : "lost lock", offset_ns, s_servo.applied_ppb);
    }
    g_tt.locked = locked;
}

static void pps_task(void *arg)
{
    pps_event_t ev;
    for (;;) {
        if (xQueueReceive(s_queue, &ev, pdMS_TO_TICKS(1000)) != pdTRUE) {
            ev.type = EV_NONE;
        }
        int64_t now_us = esp_timer_get_time();

        if (ev.type == EV_PPS) {
            g_tt.pps_edges++;
            xSemaphoreTake(s_src.lock, portMAX_DELAY);
            s_src.pps.got = true;
            xSemaphoreGive(s_src.lock);
            s_edge.valid = true;
            s_edge.used = false;
            s_edge.cap = ev.cap;
            s_edge.us = ev.us;
        } else if (ev.type == EV_PHC) {
            g_tt.phc_pps_edges++;
            s_phc_edge.valid = ev.us > s_step_us;
            s_phc_edge.cap = ev.cap;
            s_phc_edge.us = ev.us;
        } else if (ev.type == EV_RMC) {
            xSemaphoreTake(s_src.lock, portMAX_DELAY);
            s_src.nmea.got = true;
            xSemaphoreGive(s_src.lock);
            int64_t age_us = ev.us - s_edge.us;
            /* Paired at the RMC rather than at the edge, so a PHC edge just
             * after the GPS edge has been captured too. */
            int64_t phc_ns;
            if (s_edge.valid && !s_edge.used && age_us > 0 && age_us < 1000 * 1000 && phc_at_gps_edge(&phc_ns)) {
                s_edge.used = true;
                xSemaphoreTake(s_src.lock, portMAX_DELAY);
                source_add(&s_src.nmea, age_us * 1000, now_us);
                xSemaphoreGive(s_src.lock);
                int32_t qerr_ps = 0;
                if (tt_gps_qerr(ev.utc_sec, &qerr_ps)) {
                    g_tt.pps_qerr_applied++;
                }
                servo_sample(phc_ns, ev.utc_sec, qerr_ps);
            }
        }
        xSemaphoreTake(s_src.lock, portMAX_DELAY);
        source_reach_tick(now_us);
        xSemaphoreGive(s_src.lock);

        bool present = s_edge.us != 0 && now_us - s_edge.us < PPS_LOST_US;
        if (!present && g_tt.pps_present) {
            /* Holdover: keep the last frequency correction and coast. */
            ESP_LOGW(TAG, "PPS lost, holding frequency at %" PRId64 " ppb", s_servo.applied_ppb);
            g_tt.locked = false;
            s_servo.good_samples = 0;
        }
        g_tt.pps_present = present;
    }
}

esp_err_t tt_pps_start(esp_eth_handle_t eth)
{
    /* Enable the EMAC's 1588 clock. ptpd tolerates finding it initialized. */
    esp_eth_clock_cfg_t clk_cfg = {.clock_id = CLOCK_PTP_SYSTEM};
    ESP_RETURN_ON_ERROR(esp_eth_clock_init(eth, &clk_cfg), TAG, "PTP clock init");

    s_queue = xQueueCreate(8, sizeof(pps_event_t));
    s_src.lock = xSemaphoreCreateMutex();

    mcpwm_cap_timer_handle_t timer;
    mcpwm_capture_timer_config_t tcfg = {
        .group_id = 0,
        .clk_src = MCPWM_CAPTURE_CLK_SRC_PLL160M,
        .resolution_hz = CAPTURE_TIMER_HZ,
    };
    ESP_RETURN_ON_ERROR(mcpwm_new_capture_timer(&tcfg, &timer), TAG, "capture timer");
    ESP_RETURN_ON_ERROR(mcpwm_capture_timer_get_resolution(timer, &s_timer_hz), TAG, "capture timer res");

    mcpwm_capture_channel_config_t ccfg = {
        .gpio_num = CONFIG_TT_GPS_PPS_GPIO,
        .prescale = 1,
        .flags.pos_edge = true,
    };
    ESP_RETURN_ON_ERROR(mcpwm_new_capture_channel(timer, &ccfg, &s_gps_chan), TAG, "GPS PPS channel");
    ESP_RETURN_ON_ERROR(gpio_set_pull_mode(CONFIG_TT_GPS_PPS_GPIO, GPIO_PULLDOWN_ONLY), TAG, "pps pull-down");
    ccfg.gpio_num = CONFIG_TT_PHC_PPS_GPIO;
    ESP_RETURN_ON_ERROR(mcpwm_new_capture_channel(timer, &ccfg, &s_phc_chan), TAG, "PHC PPS channel");

    /* The EMAC's PPS output on the pin the PHC channel reads. After the
     * capture channel, which only enables the pin's input. 0 Hz: 1PPS. */
    esp_eth_mac_t *mac;
    ESP_RETURN_ON_ERROR(esp_eth_get_mac_instance(eth, &mac), TAG, "mac");
    ESP_RETURN_ON_ERROR(esp_eth_mac_set_pps_out_freq(mac, 0), TAG, "pps out freq");
    ESP_RETURN_ON_ERROR(esp_eth_mac_set_pps_out_gpio(mac, CONFIG_TT_PHC_PPS_GPIO), TAG, "pps out gpio");

    mcpwm_capture_event_callbacks_t cbs = {.on_cap = on_capture};
    ESP_RETURN_ON_ERROR(mcpwm_capture_channel_register_event_callbacks(s_gps_chan, &cbs, (void *)EV_PPS), TAG, "GPS cb");
    ESP_RETURN_ON_ERROR(mcpwm_capture_channel_register_event_callbacks(s_phc_chan, &cbs, (void *)EV_PHC), TAG, "PHC cb");
    ESP_RETURN_ON_ERROR(mcpwm_capture_channel_enable(s_gps_chan), TAG, "GPS enable");
    ESP_RETURN_ON_ERROR(mcpwm_capture_channel_enable(s_phc_chan), TAG, "PHC enable");
    ESP_RETURN_ON_ERROR(mcpwm_capture_timer_enable(timer), TAG, "capture timer enable");
    ESP_RETURN_ON_ERROR(mcpwm_capture_timer_start(timer), TAG, "capture timer start");

    xTaskCreate(pps_task, "pps", 4096, NULL, configMAX_PRIORITIES - 2, NULL);
    ESP_LOGI(TAG, "GPS PPS on GPIO%d, PHC PPS on GPIO%d, capture timer %" PRIu32 " Hz",
             CONFIG_TT_GPS_PPS_GPIO, CONFIG_TT_PHC_PPS_GPIO, s_timer_hz);
    return ESP_OK;
}

bool tt_time_now_utc(struct timespec *out)
{
    if (!g_tt.locked) {
        return false;
    }
    struct timespec phc;
    if (clock_gettime(CLOCK_PTP_SYSTEM, &phc) != 0) {
        return false;
    }
    *out = ns_to_ts(ts_to_ns(&phc) - TAI_OFFSET_NS);
    return true;
}
