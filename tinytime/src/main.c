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
#include "esp_ipc_isr.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_rom_sys.h"
#include "esp_system.h"
#include "esp_vfs_l2tap.h"
#include "nvs_flash.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "riscv/rv_utils.h"
#include "rom/cache.h"
#include "sdkconfig.h"

#include "tinytime.h"

static const char *TAG = "tinytime";

tt_status_t g_tt;

/*
 * The last thing before a restart (OTA, the panel's reboot), and it doesn't
 * return: it resets the whole chip.
 *
 * esp_restart() on the P4 only resets the two cores; caches, internal RAM and
 * its bus stay up. On tinyden (same chip) the next boot then now and then hit
 * a store access fault in internal RAM very early, filling one of the first
 * tasks' stacks: about one restart in five. On the first boot of a new image
 * that rolls the update back. Resetting the whole digital system (the ROM's
 * software_reset, which keeps only the RTC domain) took that to 1 in 130
 * there.
 *
 * So: park the other core in an interrupt, between critical sections (it may
 * hold a lock the restart needs inside one), write back what the data cache
 * holds of internal RAM, and reset everything. What esp_restart() would still
 * do (its watchdogs, clocks, peripherals) the system reset covers, and the
 * bootloader arms its own watchdog.
 */
static void reset_whole_chip(void)
{
    for (int i = 0; i < 10000; i++) {
        if (esp_ipc_isr_stall_other_cpu_safe() == ESP_OK) {
            break;
        }
        esp_rom_delay_us(10);
    }
    rv_utils_intr_global_disable();
    Cache_WriteBack_All(CACHE_MAP_L1_DCACHE);
    esp_rom_software_reset_system();
}

void app_main(void)
{
    /* Registered first, so it runs last (shutdown handlers run newest first) */
    esp_register_shutdown_handler(reset_whole_chip);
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
