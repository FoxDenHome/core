/*
 * Ethernet: the internal EMAC with one IP interface (DHCP or static IPv4,
 * SLAAC IPv6 plus an optional static address).
 */
#include <stdlib.h>
#include <string.h>

#include "esp_check.h"
#include "esp_eth.h"
#include "esp_event.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_system.h"
#include "freertos/FreeRTOS.h"
#include "freertos/event_groups.h"
#include "lwip/ip4_addr.h"
#include "lwip/ip6_addr.h"
#include "lwip/mem.h"
#include "sdkconfig.h"

#include "tinyden.h"

static const char *TAG = "eth";

#define LINK_UP_BIT BIT0

static EventGroupHandle_t s_events;
static esp_netif_t *s_netif;
static volatile bool s_ping_replies = true;

/* An ICMP or ICMPv6 echo request (untagged Ethernet; no IPv6 extension headers). */
static bool is_echo_request(const uint8_t *f, uint32_t len)
{
    if (len < 14 + 20) {
        return false;
    }
    uint16_t type = (f[12] << 8) | f[13];
    if (type == 0x0800) {
        uint32_t ihl = (f[14] & 0x0f) * 4;
        return f[14 + 9] == 1 && len > 14 + ihl && f[14 + ihl] == 8;
    }
    if (type == 0x86dd) {
        return len > 14 + 40 && f[14 + 6] == 58 && f[14 + 40] == 128;
    }
    return false;
}

static esp_eth_handle_t s_eth;

/*
 * A restart doesn't reset the EMAC, so its DMA could go on writing received
 * frames into internal RAM that the next boot is already using. Stop it.
 */
static void eth_shutdown(void)
{
    esp_eth_stop(s_eth);
}

/* Below this much free internal RAM, received frames and lwIP's buffers go to
 * PSRAM. Above it they stay internal: PSRAM costs about 10% of throughput. */
#define NET_TO_PSRAM_BELOW (128 * 1024)

/*
 * lwIP allocates through mem_malloc (src/CMakeLists.txt wraps it): mostly
 * the data a connection has sent and not had acknowledged, up to its 64 KiB
 * send buffer, in internal RAM (below CONFIG_SPIRAM_MALLOC_ALWAYSINTERNAL).
 * Four downloads at once left 13 KiB of it. So when it runs low, use PSRAM:
 * not always, as that costs a download about 12%. The EMAC copies each frame
 * into its own DMA buffer to send it, so PSRAM is fine.
 */
void *__real_mem_malloc(mem_size_t size);
void *__wrap_mem_malloc(mem_size_t size)
{
    if (heap_caps_get_free_size(MALLOC_CAP_INTERNAL) < NET_TO_PSRAM_BELOW) {
        void *p = heap_caps_malloc(size, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
        if (p) {
            return p;
        }
    }
    return __real_mem_malloc(size);
}

/* The netif glue's input path, except that echo requests can be dropped. */
static esp_err_t eth_input(esp_eth_handle_t eth, uint8_t *buf, uint32_t len, void *priv, void *info)
{
    if (!s_ping_replies && is_echo_request(buf, len)) {
        free(buf);
        return ESP_OK;
    }
    /*
     * The driver copies each frame into a fresh malloc(), which internal RAM
     * serves (below CONFIG_SPIRAM_MALLOC_ALWAYSINTERNAL), and lwIP keeps it
     * until the data is read: a TCP window of them per upload. With a few
     * uploads at once that is all the internal RAM there is, and TLS and
     * hardware AES fail. So when it runs low, move frames to PSRAM.
     */
    if (len >= 512 && heap_caps_get_free_size(MALLOC_CAP_INTERNAL) < NET_TO_PSRAM_BELOW) {
        uint8_t *p = heap_caps_malloc(len, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
        if (p) {
            memcpy(p, buf, len);
            free(buf);
            buf = p;
        }
    }
    return esp_netif_receive((esp_netif_t *)priv, buf, len, NULL);
}

void td_eth_set_ping_replies(bool on)
{
#if CONFIG_TD_PING_POWER_CYCLE
    if (s_ping_replies != on) {
        ESP_LOGW(TAG, "%s answering pings", on ? "back to" : "USB needs a power cycle: stopped");
    }
    s_ping_replies = on;
#endif
}

bool td_eth_ping_replies(void)
{
    return s_ping_replies;
}

static void add_static_ip6(const char *addr)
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
    esp_err_t err = esp_netif_add_ip6_address(s_netif, esp_ip6, true);
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "add IPv6 %s: %s", addr, esp_err_to_name(err));
    }
}

static void on_eth_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    switch (id) {
    case ETHERNET_EVENT_CONNECTED:
        ESP_LOGI(TAG, "link up");
        esp_netif_create_ip6_linklocal(s_netif);
        add_static_ip6(CONFIG_TD_STATIC_IP6);
        xEventGroupSetBits(s_events, LINK_UP_BIT);
        break;
    case ETHERNET_EVENT_DISCONNECTED:
        ESP_LOGW(TAG, "link down");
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
        ESP_LOGI(TAG, "IPv4 " IPSTR, IP2STR(&ev->ip_info.ip));
    } else if (id == IP_EVENT_GOT_IP6) {
        const ip_event_got_ip6_t *ev = data;
        ESP_LOGI(TAG, "IPv6 " IPV6STR, IPV62STR(ev->ip6_info.ip));
    }
}

#if CONFIG_TD_STATIC_IP
static esp_err_t apply_static_ip(void)
{
    esp_err_t err = esp_netif_dhcpc_stop(s_netif);
    ESP_RETURN_ON_FALSE(err == ESP_OK || err == ESP_ERR_ESP_NETIF_DHCP_ALREADY_STOPPED, err, TAG, "dhcpc stop");
    esp_netif_ip_info_t info = {0};
    info.ip.addr = ipaddr_addr(CONFIG_TD_STATIC_IP_ADDR);
    info.netmask.addr = ipaddr_addr(CONFIG_TD_STATIC_IP_NETMASK);
    info.gw.addr = ipaddr_addr(CONFIG_TD_STATIC_IP_GW);
    ESP_RETURN_ON_ERROR(esp_netif_set_ip_info(s_netif, &info), TAG, "set ip");
    esp_netif_dns_info_t dns = {0};
    dns.ip.type = ESP_IPADDR_TYPE_V4;
    dns.ip.u_addr.ip4.addr = ipaddr_addr(CONFIG_TD_STATIC_IP_DNS);
    return esp_netif_set_dns_info(s_netif, ESP_NETIF_DNS_MAIN, &dns);
}
#endif

esp_err_t td_eth_start(void)
{
    s_events = xEventGroupCreate();
    esp_netif_config_t netif_cfg = ESP_NETIF_DEFAULT_ETH();
    s_netif = esp_netif_new(&netif_cfg);
    ESP_RETURN_ON_FALSE(s_netif, ESP_FAIL, TAG, "netif");

    eth_mac_config_t mac_cfg = ETH_MAC_DEFAULT_CONFIG();
    eth_esp32_emac_config_t emac_cfg = ETH_ESP32_EMAC_DEFAULT_CONFIG();
    emac_cfg.smi_gpio.mdc_num = CONFIG_TD_ETH_MDC_GPIO;
    emac_cfg.smi_gpio.mdio_num = CONFIG_TD_ETH_MDIO_GPIO;
    emac_cfg.clock_config.rmii.clock_mode = EMAC_CLK_EXT_IN;
    emac_cfg.clock_config.rmii.clock_gpio = CONFIG_TD_ETH_RMII_CLK_GPIO;
    esp_eth_mac_t *mac = esp_eth_mac_new_esp32(&emac_cfg, &mac_cfg);
    ESP_RETURN_ON_FALSE(mac, ESP_FAIL, TAG, "emac");

    /* ESP-IDF 6 keeps only the generic 802.3 PHY driver in-tree; it handles
     * the IP101's link, speed and duplex. */
    eth_phy_config_t phy_cfg = ETH_PHY_DEFAULT_CONFIG();
    phy_cfg.phy_addr = CONFIG_TD_ETH_PHY_ADDR;
    phy_cfg.reset_gpio_num = CONFIG_TD_ETH_PHY_RST_GPIO;
    esp_eth_phy_t *phy = esp_eth_phy_new_generic(&phy_cfg);
    ESP_RETURN_ON_FALSE(phy, ESP_FAIL, TAG, "phy");

    esp_eth_handle_t eth;
    esp_eth_config_t eth_cfg = ETH_DEFAULT_CONFIG(mac, phy);
    ESP_RETURN_ON_ERROR(esp_eth_driver_install(&eth_cfg, &eth), TAG, "driver install");
    ESP_RETURN_ON_ERROR(esp_netif_attach(s_netif, esp_eth_new_netif_glue(eth)), TAG, "attach");
    /* After the glue's own (attach sets it): ours can drop pings. */
    ESP_RETURN_ON_ERROR(esp_eth_update_input_path_info(eth, eth_input, s_netif), TAG, "input path");
    ESP_RETURN_ON_ERROR(esp_netif_set_hostname(s_netif, CONFIG_TD_HOSTNAME), TAG, "hostname");
#if CONFIG_TD_STATIC_IP
    ESP_RETURN_ON_ERROR(apply_static_ip(), TAG, "static ip");
#endif
    ESP_RETURN_ON_ERROR(esp_event_handler_register(ETH_EVENT, ESP_EVENT_ANY_ID, on_eth_event, NULL), TAG, "eth evt");
    ESP_RETURN_ON_ERROR(esp_event_handler_register(IP_EVENT, IP_EVENT_ETH_GOT_IP, on_ip_event, NULL), TAG, "ip evt");
    ESP_RETURN_ON_ERROR(esp_event_handler_register(IP_EVENT, IP_EVENT_GOT_IP6, on_ip_event, NULL), TAG, "ip6 evt");
    ESP_RETURN_ON_ERROR(esp_eth_start(eth), TAG, "start");
    s_eth = eth;
    return esp_register_shutdown_handler(eth_shutdown);
}

esp_err_t td_eth_wait_link(uint32_t timeout_ms)
{
    EventBits_t bits = xEventGroupWaitBits(s_events, LINK_UP_BIT, pdFALSE, pdTRUE, pdMS_TO_TICKS(timeout_ms));
    return (bits & LINK_UP_BIT) ? ESP_OK : ESP_ERR_TIMEOUT;
}
