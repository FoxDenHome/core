/*
 * tinytime: GPS-disciplined NTP server and PTP grandmaster on an ESP32-P4.
 *
 *   GPS NMEA (I2C)  --> gps.c --RMC--> pps.c <--PPS edge (ETM capture)
 *                                        |
 *                            disciplines the EMAC PTP clock (TAI)
 *                                        |
 *                 +----------------------+-----------------+
 *            ntp_server.c            ptp_gm.c          metrics.c
 *            UDP 123                 ptpd, L2          HTTP /metrics
 *            both interfaces         VLAN only         both interfaces
 */
#include "esp_event.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_vfs_l2tap.h"
#include "nvs_flash.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "tinytime";

tt_status_t g_tt;

void app_main(void)
{
    ESP_LOGI(TAG, "starting");
    esp_err_t err = nvs_flash_init();
    if (err == ESP_ERR_NVS_NO_FREE_PAGES || err == ESP_ERR_NVS_NEW_VERSION_FOUND) {
        ESP_ERROR_CHECK(nvs_flash_erase());
        err = nvs_flash_init();
    }
    ESP_ERROR_CHECK(err);
    tt_ota_init();
    ESP_ERROR_CHECK(esp_netif_init());
    ESP_ERROR_CHECK(esp_event_loop_create_default());

    esp_eth_handle_t eth;
    ESP_ERROR_CHECK(tt_eth_start(&eth, NULL));

    /* The PTP clock needs the PHY's RMII reference clock, so wait for the
     * link. Keep waiting: there is nothing useful to do without Ethernet. */
    while (tt_eth_wait_link(10000) != ESP_OK) {
        ESP_LOGW(TAG, "waiting for Ethernet link");
    }

    ESP_ERROR_CHECK(tt_pps_start(eth));
    ESP_ERROR_CHECK(tt_eth_ptp_clock_ready());
    tt_gps_start();
    tt_metrics_start();
    /* Network and HTTP are up, so a bad image can still be replaced: keep it. */
    tt_ota_mark_valid();

#if CONFIG_TT_NTP_ENABLE
    tt_ntp_start();
#endif
#if CONFIG_TT_PTP_ENABLE
    ESP_ERROR_CHECK(esp_vfs_l2tap_intf_register(NULL));
    tt_ptp_gm_start();
#endif
}
