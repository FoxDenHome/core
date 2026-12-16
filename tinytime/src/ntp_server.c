/*
 * Stratum 1 NTP server (RFC 5905 server mode) on UDP port 123, IPv4 and IPv6.
 *
 * The receive timestamp is the EMAC's: the PHC time at which the request's
 * frame arrived, recorded by eth.c's input path, so lwIP and scheduling
 * latency don't count. If it is missing (the ring overflowed, or the frame
 * had none) the PHC is read in software when recvfrom() returns instead.
 * The transmit timestamp is read in software just before sendto(), like
 * most NTP servers without interleaved mode: the EMAC's transmit timestamp
 * is only known after the reply has left.
 *
 * While the clock is not locked to GPS, requests are dropped rather than
 * answered with unsynchronized time.
 *
 * Clients are tracked per address, like chrony's `clients`, in a fixed table
 * that drops the longest-idle one when full. The table is served on /status
 * only: one Prometheus series per address would grow without bound.
 */
#include <errno.h>
#include <stdlib.h>
#include <string.h>
#include <sys/select.h>
#include <unistd.h>

#include "esp_log.h"
#include "esp_netif.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "lwip/sockets.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "ntp";

#define NTP_PORT 123
#define NTP_PACKET_LEN 48
#define NTP_UNIX_OFFSET 2208988800ULL /* 1900-01-01 to 1970-01-01 */
#define NTP_MODE_CLIENT 3
#define NTP_MODE_SERVER 4
/* 2^-20 s, about 1 us: the precision of the software transmit timestamp
 * (and of the receive timestamp in the fallback case). */
#define NTP_PRECISION (-20)
/* A hardware receive timestamp further than this before the software one
 * is stale (the PHC was stepped in between, say): use the software one. */
#define HW_RX_MAX_AGE_NS (100LL * 1000 * 1000)
#define TAI_OFFSET_NS ((int64_t)CONFIG_TT_UTC_TAI_OFFSET * NS_PER_SEC)

static tt_ntp_client_t s_clients[TT_NTP_MAX_CLIENTS];
static SemaphoreHandle_t s_clients_lock;

static void track_client(const struct sockaddr_storage *peer, int version, int8_t poll, bool answered)
{
    tt_ntp_client_t key = {.family = peer->ss_family, .version = version, .poll = poll};
    if (peer->ss_family == AF_INET6) {
        memcpy(key.addr, &((const struct sockaddr_in6 *)peer)->sin6_addr, 16);
    } else if (peer->ss_family == AF_INET) {
        memcpy(key.addr, &((const struct sockaddr_in *)peer)->sin_addr, 4);
    } else {
        return;
    }
    const int64_t now = esp_timer_get_time();
    xSemaphoreTake(s_clients_lock, portMAX_DELAY);
    tt_ntp_client_t *slot = NULL, *oldest = &s_clients[0];
    for (int i = 0; i < TT_NTP_MAX_CLIENTS; i++) {
        tt_ntp_client_t *c = &s_clients[i];
        if (c->family == key.family && memcmp(c->addr, key.addr, 16) == 0) {
            slot = c;
            break;
        }
        if (c->last_us < oldest->last_us) {
            oldest = c; /* an unused slot has last_us 0, so it wins */
        }
    }
    if (!slot) {
        slot = oldest;
        *slot = key;
        slot->first_us = now;
    }
    slot->version = version;
    slot->poll = poll;
    slot->requests++;
    if (!answered) {
        slot->dropped++;
    }
    slot->last_us = now;
    xSemaphoreGive(s_clients_lock);
}

static int by_last_seen(const void *a, const void *b)
{
    int64_t la = ((const tt_ntp_client_t *)a)->last_us, lb = ((const tt_ntp_client_t *)b)->last_us;
    return la < lb ? 1 : la > lb ? -1 : 0;
}

int tt_ntp_clients(tt_ntp_client_t *out, int max)
{
    if (!s_clients_lock) {
        return 0;
    }
    int n = 0;
    xSemaphoreTake(s_clients_lock, portMAX_DELAY);
    for (int i = 0; i < TT_NTP_MAX_CLIENTS; i++) {
        if (s_clients[i].last_us) {
            out[n++] = s_clients[i];
            if (n == max) break;
        }
    }
    xSemaphoreGive(s_clients_lock);
    qsort(out, n, sizeof(*out), by_last_seen);
    return n;
}

static void put_u32(uint8_t *p, uint32_t v)
{
    p[0] = v >> 24;
    p[1] = v >> 16;
    p[2] = v >> 8;
    p[3] = v;
}

static void put_ts(uint8_t *p, const struct timespec *ts)
{
    uint32_t sec = (uint32_t)((uint64_t)ts->tv_sec + NTP_UNIX_OFFSET);
    uint32_t frac = (uint32_t)(((uint64_t)ts->tv_nsec << 32) / NS_PER_SEC);
    put_u32(p, sec);
    put_u32(p + 4, frac);
}

/* Replaces *rx (software, UTC) with the EMAC's receive timestamp of the
 * request if eth.c recorded one. */
static bool hw_rx_time(const struct sockaddr_storage *peer, const uint8_t *pkt, struct timespec *rx)
{
    struct timespec tai;
    bool found;
    if (peer->ss_family == AF_INET6) {
        const struct sockaddr_in6 *a6 = (const struct sockaddr_in6 *)peer;
        found = tt_eth_ntp_rx_time(AF_INET6, &a6->sin6_addr, a6->sin6_port, pkt + 40, &tai);
    } else if (peer->ss_family == AF_INET) {
        const struct sockaddr_in *a4 = (const struct sockaddr_in *)peer;
        found = tt_eth_ntp_rx_time(AF_INET, &a4->sin_addr, a4->sin_port, pkt + 40, &tai);
    } else {
        return false;
    }
    if (!found) {
        return false;
    }
    const int64_t hw_ns = (int64_t)tai.tv_sec * NS_PER_SEC + tai.tv_nsec - TAI_OFFSET_NS;
    const int64_t sw_ns = (int64_t)rx->tv_sec * NS_PER_SEC + rx->tv_nsec;
    if (hw_ns > sw_ns || sw_ns - hw_ns > HW_RX_MAX_AGE_NS) {
        return false;
    }
    rx->tv_sec = hw_ns / NS_PER_SEC;
    rx->tv_nsec = hw_ns % NS_PER_SEC;
    return true;
}

/*
 * Sockets. Replies must come from the address the client asked: a client
 * that queried 10.2.0.123 drops a reply from 10.1.0.123. A socket bound to
 * the wildcard address takes its reply's source from whichever interface
 * the route picks, so each global address of either interface gets its own
 * socket as well, which lwIP prefers over the wildcard one for requests to
 * that address (udp_input, SO_REUSE). The wildcard sockets still catch the
 * rest, link-local addresses, whose replies stay on their link anyway.
 * Addresses can come and go (SLAAC), so the set is synced every few seconds.
 */
#define MAX_SOCKETS 10
#define SYNC_INTERVAL_US (5 * 1000 * 1000)

typedef struct {
    int fd;              /* -1 if unused */
    bool wildcard;
    struct sockaddr_storage addr;
} ntp_socket_t;

static ntp_socket_t s_socks[MAX_SOCKETS];

static socklen_t addr_len(const struct sockaddr_storage *a)
{
    return a->ss_family == AF_INET6 ? sizeof(struct sockaddr_in6) : sizeof(struct sockaddr_in);
}

static bool same_addr(const struct sockaddr_storage *a, const struct sockaddr_storage *b)
{
    if (a->ss_family != b->ss_family) {
        return false;
    }
    if (a->ss_family == AF_INET6) {
        return memcmp(&((const struct sockaddr_in6 *)a)->sin6_addr, &((const struct sockaddr_in6 *)b)->sin6_addr, 16) == 0;
    }
    return ((const struct sockaddr_in *)a)->sin_addr.s_addr == ((const struct sockaddr_in *)b)->sin_addr.s_addr;
}

static void open_socket(const struct sockaddr_storage *addr, bool wildcard)
{
    ntp_socket_t *slot = NULL;
    for (int i = 0; i < MAX_SOCKETS && !slot; i++) {
        if (s_socks[i].fd < 0) {
            slot = &s_socks[i];
        }
    }
    if (!slot) {
        ESP_LOGW(TAG, "out of NTP sockets");
        return;
    }
    int fd = socket(addr->ss_family, SOCK_DGRAM, IPPROTO_UDP);
    if (fd < 0) {
        ESP_LOGE(TAG, "socket failed: %d", errno);
        return;
    }
    /* lwIP lets sockets share a port only if all of them set this. */
    int on = 1;
    setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &on, sizeof(on));
    if (addr->ss_family == AF_INET6) {
        setsockopt(fd, IPPROTO_IPV6, IPV6_V6ONLY, &on, sizeof(on));
    }
    if (bind(fd, (const struct sockaddr *)addr, addr_len(addr)) < 0) {
        ESP_LOGE(TAG, "bind failed: %d", errno);
        close(fd);
        return;
    }
    *slot = (ntp_socket_t){.fd = fd, .wildcard = wildcard, .addr = *addr};
}

/* Adds the global addresses of one interface to want. */
static int interface_addrs(const char *if_key, struct sockaddr_storage *want, int n, int max)
{
    esp_netif_t *netif = esp_netif_get_handle_from_ifkey(if_key);
    if (!netif) {
        return n;
    }
    esp_netif_ip_info_t ip4;
    if (esp_netif_get_ip_info(netif, &ip4) == ESP_OK && ip4.ip.addr != 0 && n < max) {
        struct sockaddr_in *a4 = (struct sockaddr_in *)&want[n++];
        *a4 = (struct sockaddr_in){.sin_family = AF_INET, .sin_port = htons(NTP_PORT)};
        a4->sin_addr.s_addr = ip4.ip.addr;
    }
    esp_ip6_addr_t ip6[LWIP_IPV6_NUM_ADDRESSES];
    const int n6 = esp_netif_get_all_ip6(netif, ip6);
    for (int i = 0; i < n6 && n < max; i++) {
        if (esp_netif_ip6_get_addr_type(&ip6[i]) == ESP_IP6_ADDR_IS_LINK_LOCAL) {
            continue;
        }
        struct sockaddr_in6 *a6 = (struct sockaddr_in6 *)&want[n++];
        *a6 = (struct sockaddr_in6){.sin6_family = AF_INET6, .sin6_port = htons(NTP_PORT)};
        memcpy(&a6->sin6_addr, ip6[i].addr, 16);
    }
    return n;
}

/* Opens a socket for each new global address and closes those of addresses
 * that are gone. */
static void sync_sockets(void)
{
    struct sockaddr_storage want[MAX_SOCKETS];
    int n = interface_addrs(TT_ETH_IF_KEY, want, 0, MAX_SOCKETS - 2);
    n = interface_addrs(TT_ETH_VLAN_IF_KEY, want, n, MAX_SOCKETS - 2);

    for (int i = 0; i < MAX_SOCKETS; i++) {
        ntp_socket_t *s = &s_socks[i];
        if (s->fd < 0 || s->wildcard) {
            continue;
        }
        bool keep = false;
        for (int j = 0; j < n && !keep; j++) {
            keep = same_addr(&s->addr, &want[j]);
        }
        if (!keep) {
            close(s->fd);
            s->fd = -1;
        }
    }
    for (int j = 0; j < n; j++) {
        bool have = false;
        for (int i = 0; i < MAX_SOCKETS && !have; i++) {
            have = s_socks[i].fd >= 0 && !s_socks[i].wildcard && same_addr(&s_socks[i].addr, &want[j]);
        }
        if (!have) {
            open_socket(&want[j], false);
        }
    }
}

static void handle_request(int fd)
{
    uint8_t pkt[NTP_PACKET_LEN + 64];
    struct sockaddr_storage peer;
    socklen_t peer_len = sizeof(peer);

    int n = recvfrom(fd, pkt, sizeof(pkt), 0, (struct sockaddr *)&peer, &peer_len);
    struct timespec rx;
    bool synced = tt_time_now_utc(&rx);
    if (n < 0) {
        return;
    }
    g_tt.ntp_requests++;

    int version = (pkt[0] >> 3) & 0x7;
    int mode = pkt[0] & 0x7;
    if (n < NTP_PACKET_LEN || mode != NTP_MODE_CLIENT || version < 1 || version > 4) {
        g_tt.ntp_malformed++;
        return;
    }
    if (!synced) {
        g_tt.ntp_dropped_unsynced++;
        track_client(&peer, version, (int8_t)pkt[2], false);
        return;
    }

    uint8_t reply[NTP_PACKET_LEN] = {0};
    reply[0] = (0 << 6) | (version << 3) | NTP_MODE_SERVER; /* LI 0: no leap warning */
    reply[1] = 1;                                           /* stratum 1 */
    reply[2] = pkt[2];                                      /* echo poll interval */
    reply[3] = (uint8_t)(int8_t)NTP_PRECISION;
    /* Root delay 0. Root dispersion 1/65536 s (~15 us), the smallest
     * non-zero value in the 16.16 format. */
    put_u32(reply + 8, 0x00000001);
    memcpy(reply + 12, "PPS", 4);

    struct timespec ref = {.tv_sec = g_tt.last_sample_utc_sec, .tv_nsec = 0};
    put_ts(reply + 16, &ref);
    memcpy(reply + 24, pkt + 40, 8); /* origin = client's transmit timestamp */
    const bool hw_rx = hw_rx_time(&peer, pkt, &rx);
    put_ts(reply + 32, &rx);

    struct timespec tx;
    if (!tt_time_now_utc(&tx)) {
        g_tt.ntp_dropped_unsynced++;
        track_client(&peer, version, (int8_t)pkt[2], false);
        return;
    }
    put_ts(reply + 40, &tx);
    bool sent = sendto(fd, reply, sizeof(reply), 0, (struct sockaddr *)&peer, peer_len) == sizeof(reply);
    if (sent) {
        g_tt.ntp_replies++;
        if (hw_rx) {
            g_tt.ntp_rx_hw++;
        } else {
            g_tt.ntp_rx_sw++;
        }
    }
    /* After the reply, so the bookkeeping adds nothing to its latency. */
    track_client(&peer, version, (int8_t)pkt[2], sent);
}

static void ntp_task(void *arg)
{
    for (int i = 0; i < MAX_SOCKETS; i++) {
        s_socks[i].fd = -1;
    }
    const struct sockaddr_in any4 = {.sin_family = AF_INET, .sin_port = htons(NTP_PORT)};
    struct sockaddr_in6 any6 = {.sin6_family = AF_INET6, .sin6_port = htons(NTP_PORT)};
    any6.sin6_addr = in6addr_any;
    open_socket((const struct sockaddr_storage *)&any4, true);
    open_socket((const struct sockaddr_storage *)&any6, true);
    ESP_LOGI(TAG, "listening on UDP %d", NTP_PORT);

    int64_t next_sync_us = 0;
    for (;;) {
        const int64_t now = esp_timer_get_time();
        if (now >= next_sync_us) {
            sync_sockets();
            next_sync_us = now + SYNC_INTERVAL_US;
        }
        fd_set rfds;
        FD_ZERO(&rfds);
        int maxfd = -1;
        for (int i = 0; i < MAX_SOCKETS; i++) {
            if (s_socks[i].fd >= 0) {
                FD_SET(s_socks[i].fd, &rfds);
                maxfd = s_socks[i].fd > maxfd ? s_socks[i].fd : maxfd;
            }
        }
        struct timeval tv = {.tv_sec = 1};
        if (maxfd < 0 || select(maxfd + 1, &rfds, NULL, NULL, &tv) <= 0) {
            if (maxfd < 0) {
                vTaskDelay(pdMS_TO_TICKS(1000));
            }
            continue;
        }
        for (int i = 0; i < MAX_SOCKETS; i++) {
            if (s_socks[i].fd >= 0 && FD_ISSET(s_socks[i].fd, &rfds)) {
                handle_request(s_socks[i].fd);
            }
        }
    }
}

void tt_ntp_start(void)
{
    s_clients_lock = xSemaphoreCreateMutex();
    /* High priority so the transmit timestamp (and a software receive
     * timestamp) is taken soon after lwIP delivers the packet. */
    xTaskCreate(ntp_task, "ntp", 4096, NULL, configMAX_PRIORITIES - 3, NULL);
}
