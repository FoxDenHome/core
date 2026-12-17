/* Wall clock from NTP. */
#include <time.h>

#include "esp_log.h"
#include "esp_netif_sntp.h"
#include "sdkconfig.h"

#include "tinyden.h"

static const char *TAG = "clock";

static void on_sync(struct timeval *tv)
{
    ESP_LOGI(TAG, "time set from %s", CONFIG_TD_NTP_SERVER);
}

void td_clock_start(void)
{
    esp_sntp_config_t cfg = ESP_NETIF_SNTP_DEFAULT_CONFIG(CONFIG_TD_NTP_SERVER);
    cfg.sync_cb = on_sync;
    if (esp_netif_sntp_init(&cfg) != ESP_OK) {
        ESP_LOGE(TAG, "SNTP init failed");
    }
}

bool td_clock_synced(void)
{
    return time(NULL) > 1700000000; /* anything after 2023 came from NTP */
}
