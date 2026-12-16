/*
 * Ethernet: the internal EMAC, one untagged IP interface and, with
 * CONFIG_TT_VLAN_ID set, a second IP interface on that 802.1Q VLAN (like
 * eth0 and eth0.2 on Linux).
 *
 * ESP-IDF has no VLAN interfaces, so this file replaces the EMAC's receive
 * path with its own:
 *   - untagged (or priority-tagged, VID 0) frames go to the untagged interface
 *   - PTP frames on the VLAN go to ptpd's L2 TAP socket with the tag kept
 *     (ptpd builds and parses tagged headers itself)
 *   - other frames on the VLAN lose their tag and go to the VLAN interface
 *   - frames on any other VLAN are dropped
 * The VLAN interface inserts the tag on transmit. Both interfaces share the
 * EMAC's MAC address.
 *
 * The same path records the EMAC's receive timestamp of NTP requests (UDP to
 * port 123, IPv4 or IPv6, either interface) for ntp_server.c. The EMAC driver
 * hands each frame's timestamp from its DMA descriptor to the input path as
 * its info argument (an eth_mac_time_t, zero if the frame has none), but lwIP
 * has no way to carry it to a socket. So the timestamps go into a small ring
 * keyed by the client's address, port and transmit timestamp, which the NTP
 * task looks up once recvfrom() returns the request.
 *
 * IPv4 replies leave through the interface that owns their source address
 * (ESP-IDF's ip4_route_src_hook), so the VLAN needs its own gateway
 * (CONFIG_TT_VLAN_IP_GW): without one, replies to off-subnet clients of the
 * VLAN address are dropped. The default route stays on the untagged
 * interface (higher route_prio).
 *
 * IPv6 gets the same per-interface gateway and source routing through two
 * lwIP hooks; see lwip_hook_nd6_get_gw() below for why RAs alone fall short.
 */
#include <stdlib.h>
#include <string.h>

#include "esp_check.h"
#include "esp_eth.h"
#include "esp_event.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_vfs_l2tap.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "freertos/event_groups.h"
#include "lwip/ip4_addr.h"
#include "esp_netif_net_stack.h"
#include "lwip/ip6_addr.h"
#include "lwip/netif.h"
#include "lwip/sockets.h"
#include "lwip_default_hooks.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "eth";

#define LINK_UP_BIT BIT0

#define ETH_T_PTP 0x88F7
#define ETH_T_IPV4 0x0800
#define ETH_T_IPV6 0x86DD
#define ETHERTYPE_OFFSET 12
#define VLAN_HDR_LEN 4
#define IP_PROTO_UDP 17
#define NTP_PORT 123
#define NTP_LEN 48
#define NTP_XMT_OFFSET 40 /* client's transmit timestamp */

static EventGroupHandle_t s_events;
static esp_eth_handle_t s_eth;
static esp_eth_mac_t *s_mac_drv;
static esp_netif_t *s_netif;
static uint8_t s_mac[ETH_ADDR_LEN];

#if CONFIG_TT_VLAN_ID
static esp_netif_t *s_vlan_netif;

/* esp_netif driver for the VLAN interface. base must come first. */
typedef struct {
    esp_netif_driver_base_t base;
} vlan_driver_t;

static vlan_driver_t s_vlan_driver;
#endif

/*
 * The EMAC has 8 perfect address filters and its driver does not merge
 * duplicates. The interfaces share a MAC address, so they ask for the same
 * IPv6 multicast addresses; count references here so each takes one slot.
 * Called from the lwIP thread only.
 */
#define MAX_SHARED_FILTERS 8
static struct {
    uint8_t mac[ETH_ADDR_LEN];
    uint8_t refs;
} s_filters[MAX_SHARED_FILTERS];

static esp_err_t shared_set_mac_filter(void *h, const uint8_t *mac, size_t mac_len, bool add)
{
    ESP_RETURN_ON_FALSE(mac_len == ETH_ADDR_LEN, ESP_ERR_INVALID_ARG, TAG, "mac len");
    int found = -1, free_slot = -1;
    for (int i = 0; i < MAX_SHARED_FILTERS; i++) {
        if (s_filters[i].refs && memcmp(s_filters[i].mac, mac, ETH_ADDR_LEN) == 0) {
            found = i;
        } else if (!s_filters[i].refs && free_slot < 0) {
            free_slot = i;
        }
    }
    if (add) {
        if (found >= 0) {
            s_filters[found].refs++;
            return ESP_OK;
        }
        ESP_RETURN_ON_FALSE(free_slot >= 0, ESP_ERR_NO_MEM, TAG, "filter table full");
        ESP_RETURN_ON_ERROR(esp_eth_ioctl(s_eth, ETH_CMD_ADD_MAC_FILTER, (void *)mac), TAG, "add filter");
        memcpy(s_filters[free_slot].mac, mac, ETH_ADDR_LEN);
        s_filters[free_slot].refs = 1;
        return ESP_OK;
    }
    if (found < 0) {
        return ESP_OK;
    }
    if (--s_filters[found].refs == 0) {
        return esp_eth_ioctl(s_eth, ETH_CMD_DEL_MAC_FILTER, (void *)mac);
    }
    return ESP_OK;
}

static void free_rx_buffer(void *h, void *buffer)
{
    free(buffer);
}

static inline uint16_t rd16(const uint8_t *p)
{
    return (uint16_t)(p[0] << 8 | p[1]);
}

/* Offers a frame to the L2 TAP sockets (ptpd). Returns true if one took it. */
static bool to_l2tap(esp_eth_handle_t eth, uint8_t *buf, uint32_t len, void *info)
{
#if CONFIG_ESP_NETIF_L2_TAP
    size_t size = len;
    esp_vfs_l2tap_eth_filter_frame(eth, buf, &size, info);
    return size == 0;
#else
    return false;
#endif
}

/*
 * Receive timestamps of recent NTP requests. Written by the EMAC's receive
 * task, read by the NTP task, possibly on the other core: a spinlock around
 * a few word copies. Big enough for a burst of requests that arrive before
 * the NTP task gets to them; an overwritten entry falls back to a software
 * timestamp.
 */
#define NTP_STAMPS 16

typedef struct {
    uint64_t xmt;   /* client's transmit timestamp, as sent */
    uint16_t port;  /* network order */
    uint8_t family; /* AF_INET or AF_INET6, 0 when free */
    uint8_t addr[16];
    eth_mac_time_t ts;
} ntp_stamp_t;

static ntp_stamp_t s_ntp_stamps[NTP_STAMPS];
static unsigned s_ntp_next;
static portMUX_TYPE s_ntp_lock = portMUX_INITIALIZER_UNLOCKED;

/* Records the timestamp of an untagged frame if it is an NTP request. */
static void ntp_stamp(const uint8_t *buf, uint32_t len, const eth_mac_time_t *ts)
{
    if (!ts || (ts->seconds == 0 && ts->nanoseconds == 0)) {
        return; /* no timestamp: not a 1588 MAC, or timestamping off */
    }
    ntp_stamp_t e = {.ts = *ts};
    const uint8_t *ip = buf + ETH_HEADER_LEN, *udp;
    const uint16_t type = rd16(buf + ETHERTYPE_OFFSET);
    if (type == ETH_T_IPV4 && len >= ETH_HEADER_LEN + 20) {
        const uint32_t ihl = (ip[0] & 0x0F) * 4;
        /* Not a later fragment: those carry no UDP header. */
        if (ip[0] >> 4 != 4 || ihl < 20 || ip[9] != IP_PROTO_UDP || (rd16(ip + 6) & 0x1FFF)) {
            return;
        }
        e.family = AF_INET;
        memcpy(e.addr, ip + 12, 4);
        udp = ip + ihl;
    } else if (type == ETH_T_IPV6 && len >= ETH_HEADER_LEN + 40) {
        /* Extension headers are not followed; NTP requests don't carry any. */
        if (ip[0] >> 4 != 6 || ip[6] != IP_PROTO_UDP) {
            return;
        }
        e.family = AF_INET6;
        memcpy(e.addr, ip + 8, 16);
        udp = ip + 40;
    } else {
        return;
    }
    if (udp + 8 + NTP_LEN > buf + len || rd16(udp + 2) != NTP_PORT) {
        return;
    }
    memcpy(&e.port, udp, 2);
    memcpy(&e.xmt, udp + 8 + NTP_XMT_OFFSET, 8);
    taskENTER_CRITICAL(&s_ntp_lock);
    s_ntp_stamps[s_ntp_next++ % NTP_STAMPS] = e;
    taskEXIT_CRITICAL(&s_ntp_lock);
}

bool tt_eth_ntp_rx_time(int family, const void *addr, uint16_t port, const uint8_t xmt[8], struct timespec *tai)
{
    uint64_t x;
    memcpy(&x, xmt, 8);
    const size_t alen = family == AF_INET6 ? 16 : 4;
    bool found = false;
    taskENTER_CRITICAL(&s_ntp_lock);
    for (int i = 0; i < NTP_STAMPS; i++) {
        ntp_stamp_t *e = &s_ntp_stamps[i];
        if (e->xmt == x && e->port == port && e->family == family && memcmp(e->addr, addr, alen) == 0) {
            tai->tv_sec = e->ts.seconds;
            tai->tv_nsec = e->ts.nanoseconds;
            e->family = 0; /* a replayed request must not reuse it */
            found = true;
            break;
        }
    }
    taskEXIT_CRITICAL(&s_ntp_lock);
    return found;
}

static esp_err_t eth_input(esp_eth_handle_t eth, uint8_t *buf, uint32_t len, void *priv, void *info)
{
    if (len > ETHERTYPE_OFFSET + VLAN_HDR_LEN + 2 && rd16(buf + ETHERTYPE_OFFSET) == ETH_T_8021Q) {
        const uint16_t vid = rd16(buf + ETHERTYPE_OFFSET + 2) & 0x0FFF;
#if CONFIG_TT_VLAN_ID
        if (vid == CONFIG_TT_VLAN_ID) {
            if (rd16(buf + ETHERTYPE_OFFSET + VLAN_HDR_LEN) == ETH_T_PTP) {
                if (!to_l2tap(eth, buf, len, info)) {
                    free(buf); /* ptpd not running yet */
                }
                return ESP_OK;
            }
            memmove(buf + ETHERTYPE_OFFSET, buf + ETHERTYPE_OFFSET + VLAN_HDR_LEN,
                    len - ETHERTYPE_OFFSET - VLAN_HDR_LEN);
            ntp_stamp(buf, len - VLAN_HDR_LEN, info);
            return esp_netif_receive(s_vlan_netif, buf, len - VLAN_HDR_LEN, NULL);
        }
#endif
        if (vid != 0) {
            free(buf); /* another VLAN */
            return ESP_OK;
        }
        /* Priority tag only: treat as untagged. */
        memmove(buf + ETHERTYPE_OFFSET, buf + ETHERTYPE_OFFSET + VLAN_HDR_LEN,
                len - ETHERTYPE_OFFSET - VLAN_HDR_LEN);
        len -= VLAN_HDR_LEN;
    }
#if !CONFIG_TT_VLAN_ID
    /* No VLAN: ptpd runs untagged on the main interface. */
    if (to_l2tap(eth, buf, len, info)) {
        return ESP_OK;
    }
#endif
    ntp_stamp(buf, len, info);
    return esp_netif_receive(s_netif, buf, len, NULL);
}

#if CONFIG_TT_VLAN_ID
static esp_err_t vlan_transmit(void *h, void *buffer, size_t len)
{
    const uint8_t *frame = buffer;
    if (len < ETH_HEADER_LEN) {
        return ESP_ERR_INVALID_SIZE;
    }
    const uint16_t tci = CONFIG_TT_VLAN_PCP << 13 | CONFIG_TT_VLAN_ID;
    uint8_t hdr[ETHERTYPE_OFFSET + VLAN_HDR_LEN];
    memcpy(hdr, frame, ETHERTYPE_OFFSET); /* destination, source */
    hdr[12] = ETH_T_8021Q >> 8;
    hdr[13] = ETH_T_8021Q & 0xFF;
    hdr[14] = tci >> 8;
    hdr[15] = tci & 0xFF;
    return esp_eth_transmit_vargs(s_eth, 2, hdr, sizeof(hdr), (void *)(frame + ETHERTYPE_OFFSET),
                                  len - ETHERTYPE_OFFSET);
}

static esp_err_t vlan_post_attach(esp_netif_t *netif, esp_netif_iodriver_handle h)
{
    vlan_driver_t *drv = h;
    drv->base.netif = netif;
    const esp_netif_driver_ifconfig_t cfg = {
        .handle = drv,
        .transmit = vlan_transmit,
        .driver_free_rx_buffer = free_rx_buffer,
        .driver_set_mac_filter = shared_set_mac_filter,
    };
    ESP_RETURN_ON_ERROR(esp_netif_set_driver_config(netif, &cfg), TAG, "vlan driver");
    return esp_netif_set_mac(netif, s_mac);
}
#endif

static void add_static_ip6(esp_netif_t *netif, const char *addr)
{
    if (!addr[0]) {
        return;
    }
    ip6_addr_t ip6;
    if (!ip6addr_aton(addr, &ip6)) {
        ESP_LOGE(TAG, "bad IPv6 address %s", addr);
        return;
    }
    esp_ip6_addr_t esp_ip6;
    memcpy(esp_ip6.addr, ip6.addr, sizeof(esp_ip6.addr));
    esp_ip6.zone = 0;
    esp_err_t err = esp_netif_add_ip6_address(netif, esp_ip6, true);
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "add IPv6 %s: %s", addr, esp_err_to_name(err));
    }
}

/*
 * Static IPv6 gateways, any for none. Set before the interfaces start, read
 * by the hooks below in the lwIP thread.
 */
static ip6_addr_t s_gw6;
#if CONFIG_TT_VLAN_ID
static ip6_addr_t s_vlan_gw6;
#endif

static void parse_gw6(ip6_addr_t *gw, const char *addr)
{
    ip6_addr_set_zero(gw);
    if (addr[0] && !ip6addr_aton(addr, gw)) {
        ESP_LOGE(TAG, "bad IPv6 gateway %s", addr);
        ip6_addr_set_zero(gw);
    }
}

/*
 * Next hop for an off-link destination on netif (CONFIG_LWIP_HOOK_ND6_GET_GW).
 *
 * lwIP learns IPv6 routers only from Router Advertisements. After link up it
 * solicits them three times, 4 s apart (nd6_tmr, LWIP_ND6_MAX_MULTICAST_SOLICIT).
 * If those are lost (switch port not forwarding yet, router slow) there is no
 * router until the next unsolicited RA, which routers send every few minutes
 * (up to 600 s by default), and until then every packet to an off-link
 * address fails with ERR_RTE: NTP's sendto() fails, pings go unanswered. A
 * static gateway, like the IPv4 one, makes that deterministic. It takes
 * precedence over routers from RAs; NULL (none configured) leaves them to lwIP.
 */
const ip6_addr_t *lwip_hook_nd6_get_gw(struct netif *netif, const ip6_addr_t *dest)
{
    ip6_addr_t *gw = NULL;
    if (s_netif && netif == esp_netif_get_netif_impl(s_netif)) {
        gw = &s_gw6;
    }
#if CONFIG_TT_VLAN_ID
    if (s_vlan_netif && netif == esp_netif_get_netif_impl(s_vlan_netif)) {
        gw = &s_vlan_gw6;
    }
#endif
    if (!gw || ip6_addr_isany(gw)) {
        return NULL;
    }
    /* A link-local gateway is only meaningful in this interface's zone. */
    ip6_addr_assign_zone(gw, IP6_UNICAST, netif);
    return gw;
}

/*
 * Interface for a packet from src to dest (CONFIG_LWIP_HOOK_IP6_ROUTE), run
 * after lwIP's own rules for link-local addresses. Packets to off-link
 * addresses leave through the interface that owns their source address, as
 * IPv4 does (ip4_route_src_hook), and so reach that interface's gateway.
 * Without this lwIP sends them to whichever router it learned first, on
 * either interface, with a source address that does not belong there.
 *
 * Returning NULL keeps lwIP's choice. That covers destinations on the subnet
 * of either interface, which lwIP delivers directly, and an unspecified
 * source: sockets bound to :: (ntp_server.c) route by destination only, then
 * take a source address from the chosen interface.
 */
struct netif *lwip_hook_ip6_route(const ip6_addr_t *src, const ip6_addr_t *dest)
{
    if (ip6_addr_isany(src)) {
        return NULL;
    }
    struct netif *netif, *out = NULL;
    NETIF_FOREACH(netif) {
        if (!netif_is_up(netif) || !netif_is_link_up(netif)) {
            continue;
        }
        for (int i = 0; i < LWIP_IPV6_NUM_ADDRESSES; i++) {
            if (!ip6_addr_isvalid(netif_ip6_addr_state(netif, i))) {
                continue;
            }
            const ip6_addr_t *a = netif_ip6_addr(netif, i);
            if (ip6_addr_net_eq(dest, a)) {
                return NULL; /* on-link */
            }
            if (ip6_addr_zoneless_eq(src, a)) {
                out = netif;
            }
        }
    }
    return out;
}

static void on_eth_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    switch (id) {
#if CONFIG_TT_VLAN_ID
    /* The netif glue handles the untagged interface. Mirror it for the VLAN. */
    case ETHERNET_EVENT_START:
        esp_netif_action_start(s_vlan_netif, base, id, data);
        break;
    case ETHERNET_EVENT_STOP:
        esp_netif_action_stop(s_vlan_netif, base, id, data);
        break;
#endif
    case ETHERNET_EVENT_CONNECTED:
        ESP_LOGI(TAG, "link up");
        esp_netif_create_ip6_linklocal(s_netif);
        add_static_ip6(s_netif, CONFIG_TT_STATIC_IP6);
#if CONFIG_TT_VLAN_ID
        esp_netif_action_connected(s_vlan_netif, base, id, data);
        esp_netif_create_ip6_linklocal(s_vlan_netif);
        add_static_ip6(s_vlan_netif, CONFIG_TT_VLAN_STATIC_IP6);
#endif
        xEventGroupSetBits(s_events, LINK_UP_BIT);
        break;
    case ETHERNET_EVENT_DISCONNECTED:
        ESP_LOGW(TAG, "link down");
#if CONFIG_TT_VLAN_ID
        esp_netif_action_disconnected(s_vlan_netif, base, id, data);
#endif
        xEventGroupClearBits(s_events, LINK_UP_BIT);
        break;
    default:
        break;
    }
}

static void on_ip_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    if (id == IP_EVENT_ETH_GOT_IP) {
        const ip_event_got_ip_t *ev = data;
        ESP_LOGI(TAG, "%s IPv4 " IPSTR, esp_netif_get_desc(ev->esp_netif), IP2STR(&ev->ip_info.ip));
    } else if (id == IP_EVENT_GOT_IP6) {
        const ip_event_got_ip6_t *ev = data;
        ESP_LOGI(TAG, "%s IPv6 " IPV6STR, esp_netif_get_desc(ev->esp_netif), IPV62STR(ev->ip6_info.ip));
    }
}

/* gw and dns may be NULL or empty. */
static esp_err_t apply_static_ip(esp_netif_t *netif, const char *addr, const char *mask, const char *gw,
                                 const char *dns)
{
    esp_err_t err = esp_netif_dhcpc_stop(netif);
    ESP_RETURN_ON_FALSE(err == ESP_OK || err == ESP_ERR_ESP_NETIF_DHCP_ALREADY_STOPPED, err, TAG, "dhcpc stop");
    esp_netif_ip_info_t info = {0};
    info.ip.addr = ipaddr_addr(addr);
    info.netmask.addr = ipaddr_addr(mask);
    if (gw && gw[0]) {
        info.gw.addr = ipaddr_addr(gw);
    }
    ESP_RETURN_ON_ERROR(esp_netif_set_ip_info(netif, &info), TAG, "set ip");
    if (dns && dns[0]) {
        esp_netif_dns_info_t dns_info = {0};
        dns_info.ip.type = ESP_IPADDR_TYPE_V4;
        dns_info.ip.u_addr.ip4.addr = ipaddr_addr(dns);
        ESP_RETURN_ON_ERROR(esp_netif_set_dns_info(netif, ESP_NETIF_DNS_MAIN, &dns_info), TAG, "dns");
    }
    return ESP_OK;
}

esp_err_t tt_eth_start(esp_eth_handle_t *out_eth, esp_netif_t **out_netif)
{
    s_events = xEventGroupCreate();

    esp_netif_config_t netif_cfg = ESP_NETIF_DEFAULT_ETH();
    s_netif = esp_netif_new(&netif_cfg);
    ESP_RETURN_ON_FALSE(s_netif, ESP_FAIL, TAG, "netif");

    eth_mac_config_t mac_cfg = ETH_MAC_DEFAULT_CONFIG();
    eth_esp32_emac_config_t emac_cfg = ETH_ESP32_EMAC_DEFAULT_CONFIG();
    emac_cfg.smi_gpio.mdc_num = CONFIG_TT_ETH_MDC_GPIO;
    emac_cfg.smi_gpio.mdio_num = CONFIG_TT_ETH_MDIO_GPIO;
    emac_cfg.clock_config.rmii.clock_mode = EMAC_CLK_EXT_IN;
    emac_cfg.clock_config.rmii.clock_gpio = CONFIG_TT_ETH_RMII_CLK_GPIO;
    esp_eth_mac_t *mac = esp_eth_mac_new_esp32(&emac_cfg, &mac_cfg);
    ESP_RETURN_ON_FALSE(mac, ESP_FAIL, TAG, "emac");
    s_mac_drv = mac;

    /* ESP-IDF 6 keeps only the generic 802.3 PHY driver in-tree. It covers
     * link, speed and duplex for IP101, LAN87xx and RTL8201, which is all
     * tinytime needs. */
    eth_phy_config_t phy_cfg = ETH_PHY_DEFAULT_CONFIG();
    phy_cfg.phy_addr = CONFIG_TT_ETH_PHY_ADDR;
    phy_cfg.reset_gpio_num = CONFIG_TT_ETH_PHY_RST_GPIO;
    esp_eth_phy_t *phy = esp_eth_phy_new_generic(&phy_cfg);
    ESP_RETURN_ON_FALSE(phy, ESP_FAIL, TAG, "phy");

    esp_eth_config_t eth_cfg = ETH_DEFAULT_CONFIG(mac, phy);
    ESP_RETURN_ON_ERROR(esp_eth_driver_install(&eth_cfg, &s_eth), TAG, "driver install");
    ESP_RETURN_ON_ERROR(esp_eth_ioctl(s_eth, ETH_CMD_G_MAC_ADDR, s_mac), TAG, "mac addr");
    ESP_RETURN_ON_ERROR(esp_netif_attach(s_netif, esp_eth_new_netif_glue(s_eth)), TAG, "attach");
    /* Same as the glue's driver config, with the shared filter table. */
    const esp_netif_driver_ifconfig_t eth_drv = {
        .handle = s_eth,
        .transmit = esp_eth_transmit,
        .driver_free_rx_buffer = free_rx_buffer,
        .driver_set_mac_filter = shared_set_mac_filter,
    };
    ESP_RETURN_ON_ERROR(esp_netif_set_driver_config(s_netif, &eth_drv), TAG, "eth driver");

    ESP_RETURN_ON_ERROR(esp_netif_set_hostname(s_netif, CONFIG_TT_HOSTNAME), TAG, "hostname");
#if CONFIG_TT_STATIC_IP
    ESP_RETURN_ON_ERROR(apply_static_ip(s_netif, CONFIG_TT_STATIC_IP_ADDR, CONFIG_TT_STATIC_IP_NETMASK,
                                        CONFIG_TT_STATIC_IP_GW, CONFIG_TT_STATIC_IP_DNS),
                        TAG, "static ip");
#endif
    parse_gw6(&s_gw6, CONFIG_TT_STATIC_IP6_GW);

#if CONFIG_TT_VLAN_ID
    esp_netif_inherent_config_t vlan_base = ESP_NETIF_INHERENT_DEFAULT_ETH();
    vlan_base.if_key = TT_ETH_VLAN_IF_KEY;
    vlan_base.if_desc = "vlan";
    vlan_base.route_prio = 40; /* default route stays on the untagged interface */
    const esp_netif_config_t vlan_cfg = {
        .base = &vlan_base,
        .driver = NULL,
        .stack = ESP_NETIF_NETSTACK_DEFAULT_ETH,
    };
    s_vlan_netif = esp_netif_new(&vlan_cfg);
    ESP_RETURN_ON_FALSE(s_vlan_netif, ESP_FAIL, TAG, "vlan netif");
    s_vlan_driver.base.post_attach = vlan_post_attach;
    ESP_RETURN_ON_ERROR(esp_netif_attach(s_vlan_netif, &s_vlan_driver), TAG, "vlan attach");
    ESP_RETURN_ON_ERROR(esp_netif_set_hostname(s_vlan_netif, CONFIG_TT_HOSTNAME), TAG, "vlan hostname");
#if CONFIG_TT_VLAN_STATIC_IP
    ESP_RETURN_ON_ERROR(apply_static_ip(s_vlan_netif, CONFIG_TT_VLAN_IP_ADDR, CONFIG_TT_VLAN_IP_NETMASK,
                                        CONFIG_TT_VLAN_IP_GW, NULL),
                        TAG, "vlan static ip");
#endif
    parse_gw6(&s_vlan_gw6, CONFIG_TT_VLAN_IP6_GW);
#endif

    /* Replace the glue's receive path (set by esp_netif_attach above). */
    ESP_RETURN_ON_ERROR(esp_eth_update_input_path_info(s_eth, eth_input, NULL), TAG, "input path");

    ESP_RETURN_ON_ERROR(esp_event_handler_register(ETH_EVENT, ESP_EVENT_ANY_ID, on_eth_event, NULL), TAG, "eth evt");
    ESP_RETURN_ON_ERROR(esp_event_handler_register(IP_EVENT, IP_EVENT_ETH_GOT_IP, on_ip_event, NULL), TAG, "ip evt");
    ESP_RETURN_ON_ERROR(esp_event_handler_register(IP_EVENT, IP_EVENT_GOT_IP6, on_ip_event, NULL), TAG, "ip6 evt");

    ESP_RETURN_ON_ERROR(esp_eth_start(s_eth), TAG, "start");

    *out_eth = s_eth;
    if (out_netif) {
        *out_netif = s_netif;
    }
    return ESP_OK;
}

esp_err_t tt_eth_ptp_clock_ready(void)
{
    /* Timestamp every received frame, not only PTP event messages: NTP
     * requests need it, and the EMAC's PTP filter looks for EtherType 0x88F7
     * right after the MAC addresses, so it would skip tagged PTP frames.
     * ptpd is unaffected: it still sees only PTP frames, and ignores the
     * timestamps of general messages that now get one too. */
    return esp_eth_mac_enable_ts4all(s_mac_drv, true);
}

esp_err_t tt_eth_wait_link(uint32_t timeout_ms)
{
    EventBits_t bits = xEventGroupWaitBits(s_events, LINK_UP_BIT, pdFALSE, pdTRUE, pdMS_TO_TICKS(timeout_ms));
    return (bits & LINK_UP_BIT) ? ESP_OK : ESP_ERR_TIMEOUT;
}
