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
        "cert.c"
        "web.c"
    INCLUDE_DIRS "."
    REQUIRES
        esp_eth
        esp_netif
        esp_event
        esp_timer
        esp_http_server
        esp_https_server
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

# The web UI's page. app.js is built from web/app.ts by tools/build_web.py,
# PlatformIO's pre-script, before CMake runs.
set(WEB_JS "${CMAKE_BINARY_DIR}/web/app.js")
if(NOT EXISTS "${WEB_JS}")
    message(FATAL_ERROR "${WEB_JS} is missing: build with pio (tools/build_web.py makes it)")
endif()
target_add_binary_data(${COMPONENT_LIB} "${WEB_JS}" TEXT)
target_add_binary_data(${COMPONENT_LIB} "web/index.html" TEXT)
target_add_binary_data(${COMPONENT_LIB} "web/app.css" TEXT)

# Secrets, baked in at build time (CI passes them). See secrets.c.
if(NOT "$ENV{TD_OTA_PASSWORD}" STREQUAL "")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE "TD_OTA_PASSWORD=\"$ENV{TD_OTA_PASSWORD}\"")
endif()
if(NOT "$ENV{TD_KANIDM_TOKEN}" STREQUAL "")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE "TD_KANIDM_TOKEN=\"$ENV{TD_KANIDM_TOKEN}\"")
endif()
# lwIP's allocations go to PSRAM when internal RAM runs low (eth.c)
target_link_libraries(${COMPONENT_LIB} INTERFACE "-Wl,--wrap=mem_malloc")
