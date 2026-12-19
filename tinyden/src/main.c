/*
 * tinyden: a small mirrored file vault on an ESP32-P4.
 *
 *   USB sticks (hub on the HS port) --> storage.c: denfs mirror, scrubs
 *                                          |
 *   SSH clients --> sftp.c (densftp/wolfSSH) --> keys from kanidm.c
 *
 *   metrics.c: HTTP /metrics and OTA (ota.c)
 */
#include "bootloader_random.h"
#include "esp_event.h"
#include "esp_ipc_isr.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_random.h"
#include "esp_rom_sys.h"
#include "esp_system.h"
#include "riscv/rv_utils.h"
#include "rom/cache.h"
#include "nvs_flash.h"
#include "sdkconfig.h"

#include "tinyden.h"

static const char *TAG = "tinyden";

td_status_t g_td;

/* wolfCrypt's seed source (user_settings.h) */
int tinyden_rand_seed(unsigned char *output, unsigned int sz)
{
    esp_fill_random(output, sz);
    return 0;
}

/*
 * The last thing before a restart (shutdown handlers run newest first, and
 * this is the first), and it doesn't return: it resets the whole chip.
 *
 * esp_restart() on the P4 only resets the two cores; caches, internal RAM and
 * its bus stay up. Now and then the next boot then hit a store access fault
 * in internal RAM very early, filling the stack of one of the first tasks
 * (the FreeRTOS timer task, right after IDLE1's): about one restart in five,
 * idle or not. When that's the first boot of a new image, the bootloader
 * rolls the update back. Parking the other core first made it rarer, not
 * gone. Resetting the whole digital system (what the ROM's software_reset
 * does, keeping only the RTC domain) clears whatever was left: 0 panics in
 * 40 restarts.
 *
 * So: park the other core in an interrupt, between critical sections (it may
 * hold a lock the restart needs inside one), write back what the data cache
 * holds of internal RAM and PSRAM, and reset everything. What esp_restart()
 * would still do (its watchdogs, clocks, peripherals) the system reset
 * covers, and the bootloader arms its own watchdog.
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
    esp_register_shutdown_handler(reset_whole_chip);
    ESP_LOGI(TAG, "starting");
    /* No radio on the P4: turn on the RNG's entropy source for good, so
     * esp_random() is a true RNG for host keys and SSH sessions. It shares
     * the SAR ADC, which nothing here uses. */
    bootloader_random_enable();

    esp_err_t err = nvs_flash_init();
    if (err == ESP_ERR_NVS_NO_FREE_PAGES || err == ESP_ERR_NVS_NEW_VERSION_FOUND) {
        ESP_ERROR_CHECK(nvs_flash_erase());
        err = nvs_flash_init();
    }
    ESP_ERROR_CHECK(err);
    td_ota_init();
    ESP_ERROR_CHECK(esp_netif_init());
    ESP_ERROR_CHECK(esp_event_loop_create_default());

    td_storage_start(); /* sticks settle while the network comes up */
    td_clock_start();   /* before DHCP, so it asks for NTP servers */
    ESP_ERROR_CHECK(td_eth_start());
    while (td_eth_wait_link(10000) != ESP_OK) {
        ESP_LOGW(TAG, "waiting for Ethernet link");
    }
    td_kanidm_init();
    td_hwcrypto_start(); /* before SFTP, which offers AES-GCM only if it works */
    td_sftp_start();
    td_cert_init();
    td_web_start();     /* before the HTTP server, whose POST /cert reloads it */
    td_metrics_start();
    /* Network and HTTP are up, so a bad image can still be replaced: keep it. */
    td_ota_mark_valid();
}
