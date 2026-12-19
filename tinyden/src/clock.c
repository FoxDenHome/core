/*
 * Wall clock from NTP: the servers DHCP hands out (the gateway's ntpd on
 * every VLAN), or CONFIG_TD_NTP_SERVER if set. Start before Ethernet, so the
 * first DHCP request already asks for NTP servers.
 */
#include <time.h>

#include "esp_log.h"
#include "esp_netif_sntp.h"
#include "esp_sntp.h"
#include "lwip/ip_addr.h"
#include "sdkconfig.h"

#include "tinyden.h"

static const char *TAG = "clock";

static void on_sync(struct timeval *tv)
{
    char from[48] = "?";
    const ip_addr_t *ip = esp_sntp_getserver(0);
    if (ip) {
        ipaddr_ntoa_r(ip, from, sizeof(from));
    }
    ESP_LOGI(TAG, "time set (servers from %s, first %s)", CONFIG_TD_NTP_SERVER[0] ? "config" : "DHCP", from);
}

void td_clock_start(void)
{
    esp_sntp_config_t cfg;
    if (CONFIG_TD_NTP_SERVER[0]) {
        cfg = (esp_sntp_config_t)ESP_NETIF_SNTP_DEFAULT_CONFIG(CONFIG_TD_NTP_SERVER);
    } else {
        cfg = (esp_sntp_config_t)ESP_NETIF_SNTP_DEFAULT_CONFIG_MULTIPLE(0, {});
        cfg.server_from_dhcp = true;
    }
    cfg.sync_cb = on_sync;
    if (esp_netif_sntp_init(&cfg) != ESP_OK) {
        ESP_LOGE(TAG, "SNTP init failed");
    }
}

bool td_clock_synced(void)
{
    return time(NULL) > 1700000000; /* anything after 2023 came from NTP */
}
