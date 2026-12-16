idf_component_register(
    SRCS
        "main.c"
        "eth.c"
        "gps.c"
        "pps.c"
        "ntp_server.c"
        "ptp_gm.c"
        "metrics.c"
        "status.c"
        "ota.c"
        "control.c"
    INCLUDE_DIRS "."
    EMBED_FILES "panel.html"
    REQUIRES
        esp_eth
        esp_netif
        esp_event
        esp_timer
        esp_http_server
        app_update
        esp_app_format
        mbedtls
        nvs_flash
        esp_driver_gpio
        esp_driver_mcpwm
        esp_driver_i2c
        esp_hw_support
        lwip
        ptpd
)

# OTA password, baked in at build time (CI passes its secret). See ota.c.
if(NOT "$ENV{TT_OTA_PASSWORD}" STREQUAL "")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE "TT_OTA_PASSWORD=\"$ENV{TT_OTA_PASSWORD}\"")
endif()
