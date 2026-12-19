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

# The control panel: panel.html with its script, built from panel.ts by
# esbuild (type-stripped only: CI type-checks it with tsc), inlined
find_program(ESBUILD esbuild)
if(NOT ESBUILD)
    message(FATAL_ERROR "esbuild is needed for the panel's script (panel.ts): "
        "nix shell nixpkgs#esbuild -c pio run")
endif()
set(PANEL_JS "${CMAKE_CURRENT_BINARY_DIR}/panel.js")
set(PANEL_HTML "${CMAKE_CURRENT_BINARY_DIR}/panel.html")
add_custom_command(
    OUTPUT "${PANEL_HTML}"
    COMMAND "${ESBUILD}" "${CMAKE_CURRENT_SOURCE_DIR}/panel.ts" --format=iife --target=es2020
        --minify --log-level=warning "--outfile=${PANEL_JS}"
    COMMAND "${CMAKE_COMMAND}" "-DHTML=${CMAKE_CURRENT_SOURCE_DIR}/panel.html" "-DSCRIPT=${PANEL_JS}"
        "-DTAG=<script src=\"panel.js\"></script>" "-DOUT=${PANEL_HTML}"
        -P "${CMAKE_CURRENT_SOURCE_DIR}/../cmake/inline-script.cmake"
    DEPENDS panel.ts panel.html ../cmake/inline-script.cmake
    VERBATIM)
add_custom_target(tinytime_panel DEPENDS "${PANEL_HTML}")
add_dependencies(${COMPONENT_LIB} tinytime_panel)
target_add_binary_data(${COMPONENT_LIB} "${PANEL_HTML}" TEXT)

# OTA password, baked in at build time (CI passes its secret). See ota.c.
if(NOT "$ENV{TT_OTA_PASSWORD}" STREQUAL "")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE "TT_OTA_PASSWORD=\"$ENV{TT_OTA_PASSWORD}\"")
endif()
