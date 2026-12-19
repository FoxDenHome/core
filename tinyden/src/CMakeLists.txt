idf_component_register(
    SRCS
        "main.c"
        "eth.c"
        "clock.c"
        "secrets.c"
        "storage.c"
        "kanidm.c"
        "sftp.c"
        "metrics.c"
        "ota.c"
        "hwcrypto.c"
        "usbrescue.c"
    INCLUDE_DIRS "."
    REQUIRES
        esp_eth
        esp_netif
        esp_event
        esp_timer
        esp_http_server
        esp_http_client
        esp-tls
        mbedtls
        app_update
        esp_app_format
        nvs_flash
        esp_hw_support
        bootloader_support
        lwip
        denfs
        densftp
        wolfssl
)

# Secrets, baked in at build time (CI passes them). See secrets.c.
if(NOT "$ENV{TD_OTA_PASSWORD}" STREQUAL "")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE "TD_OTA_PASSWORD=\"$ENV{TD_OTA_PASSWORD}\"")
endif()
if(NOT "$ENV{TD_KANIDM_TOKEN}" STREQUAL "")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE "TD_KANIDM_TOKEN=\"$ENV{TD_KANIDM_TOKEN}\"")
endif()
# lwIP's allocations go to PSRAM when internal RAM runs low (eth.c)
target_link_libraries(${COMPONENT_LIB} INTERFACE "-Wl,--wrap=mem_malloc")
