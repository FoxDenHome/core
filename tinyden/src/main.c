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
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_random.h"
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

void app_main(void)
{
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
    td_metrics_start();
    /* Network and HTTP are up, so a bad image can still be replaced: keep it. */
    td_ota_mark_valid();
}
