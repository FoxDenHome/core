/*
 * PTP grandmaster using the ptpd port from ESP-IDF's examples (vendored in
 * components/ptpd). Server only: BMCA is off, so ptpd never steers the clock
 * that pps.c disciplines.
 *
 * Transport is IEEE 802.3 (Layer 2, E2E), not UDP. linuxptp clients need
 * `network_transport L2`. With CONFIG_TT_VLAN_ID set, ptpd sends and receives
 * 802.1Q-tagged frames on that VLAN only (eth.c routes them).
 *
 * ptpd starts once the clock first locks to GPS. It keeps announcing the
 * configured clockClass through holdover. Dropping the class when PPS is lost
 * is still to do.
 *
 * ptpd reports each message through msg_hook. Counts per message type go to
 * /metrics; the clients (by the port identity of their Delay_Req) and any other
 * grandmaster announcing in the domain go to /status.
 */
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>

#include "esp_log.h"
#include "esp_mac.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "ptpd.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "ptp";

static SemaphoreHandle_t s_lock;
static tt_ptp_counters_t s_counters;
static tt_ptp_peer_t s_peers[TT_PTP_MAX_PEERS];
/* ptpd's clock identity, EUI-64 from the Ethernet MAC: never a peer. */
static uint8_t s_own_identity[8];

static int msg_index(uint8_t msgtype)
{
    switch (msgtype) {
    case 0: return TT_PTP_SYNC;
    case 1: return TT_PTP_DELAY_REQ;
    case 8: return TT_PTP_FOLLOW_UP;
    case 9: return TT_PTP_DELAY_RESP;
    case 11: return TT_PTP_ANNOUNCE;
    }
    return -1;
}

static void track_peer(const uint8_t *identity, uint16_t port, bool master)
{
    const int64_t now = esp_timer_get_time();
    tt_ptp_peer_t *slot = NULL, *oldest = &s_peers[0];
    for (int i = 0; i < TT_PTP_MAX_PEERS; i++) {
        tt_ptp_peer_t *p = &s_peers[i];
        if (p->last_us && p->master == master && p->port == port && memcmp(p->identity, identity, 8) == 0) {
            slot = p;
            break;
        }
        if (p->last_us < oldest->last_us) {
            oldest = p;
        }
    }
    if (!slot) {
        slot = oldest;
        *slot = (tt_ptp_peer_t){.port = port, .master = master};
        memcpy(slot->identity, identity, 8);
    }
    slot->messages++;
    slot->last_us = now;
}

static void msg_hook(bool tx, bool ok, uint8_t msgtype, const uint8_t *identity, uint16_t port)
{
    int i = msg_index(msgtype);
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (tx && !ok) {
        s_counters.tx_errors++;
    } else if (i >= 0) {
        (tx ? s_counters.tx : s_counters.rx)[i]++;
    }
    if (!tx && identity && memcmp(identity, s_own_identity, 8) != 0) {
        if (i == TT_PTP_DELAY_REQ) {
            track_peer(identity, port, false);
        } else if (i == TT_PTP_ANNOUNCE) {
            track_peer(identity, port, true);
        }
    }
    xSemaphoreGive(s_lock);
}

static int by_last_seen(const void *a, const void *b)
{
    int64_t la = ((const tt_ptp_peer_t *)a)->last_us, lb = ((const tt_ptp_peer_t *)b)->last_us;
    return la < lb ? 1 : la > lb ? -1 : 0;
}

int tt_ptp_peers(tt_ptp_peer_t *out, int max, tt_ptp_counters_t *counters)
{
    if (!s_lock) {
        memset(counters, 0, sizeof(*counters));
        return 0;
    }
    int n = 0;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    *counters = s_counters;
    for (int i = 0; i < TT_PTP_MAX_PEERS && n < max; i++) {
        if (s_peers[i].last_us) {
            out[n++] = s_peers[i];
        }
    }
    xSemaphoreGive(s_lock);
    qsort(out, n, sizeof(*out), by_last_seen);
    return n;
}

static void ptp_task(void *arg)
{
    while (!g_tt.locked) {
        vTaskDelay(pdMS_TO_TICKS(500));
    }

    struct ptpd_config_s cfg = {
        .interface = TT_ETH_IF_KEY,
        .clock = "ptpclock",
        .client_only = false,
        .hardware_ts = true,
        .delay_e2e = false, /* only matters for a client */
        .bmca = false,
        .af = AF_INET,
        .msg_hook = msg_hook,
#if CONFIG_TT_VLAN_ID
        .vlan_tci = CONFIG_TT_VLAN_PCP << 13 | CONFIG_TT_VLAN_ID,
#endif
    };
    for (;;) {
        ESP_LOGI(TAG, "starting ptpd as grandmaster");
        g_tt.ptp_running = true;
        int rc = ptpd_start(&cfg); /* runs the daemon loop in this task */
        g_tt.ptp_running = false;
        xSemaphoreTake(s_lock, portMAX_DELAY);
        s_counters.restarts++;
        xSemaphoreGive(s_lock);
        ESP_LOGE(TAG, "ptpd exited (%d), restarting in 5 s", rc);
        vTaskDelay(pdMS_TO_TICKS(5000));
    }
}

void tt_ptp_gm_start(void)
{
    s_lock = xSemaphoreCreateMutex();
    uint8_t mac[6];
    if (esp_read_mac(mac, ESP_MAC_ETH) == ESP_OK) {
        const uint8_t id[8] = {mac[0], mac[1], mac[2], 0xff, 0xfe, mac[3], mac[4], mac[5]};
        memcpy(s_own_identity, id, 8);
    }
    xTaskCreate(ptp_task, "ptpd", 6144, NULL, 12, NULL);
}
