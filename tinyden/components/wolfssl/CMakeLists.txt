# wolfCrypt from wolfSSL (fetched, see cmake/deps.cmake), configured by
# include/user_settings.h. An ESP-IDF component in the firmware, a static
# library on Linux.
include(${CMAKE_CURRENT_LIST_DIR}/../../cmake/deps.cmake)
td_fetch(wolfssl ${TD_WOLFSSL_REF} WOLFSSL_DIR)
set(WC ${WOLFSSL_DIR}/wolfcrypt/src)
file(GLOB WOLFCRYPT_SRCS ${WC}/*.c)
# Included by other files, not built on their own
list(REMOVE_ITEM WOLFCRYPT_SRCS ${WC}/misc.c ${WC}/evp.c)
set(WOLFSSL_INCS ${CMAKE_CURRENT_LIST_DIR}/include ${WOLFSSL_DIR})

if(ESP_PLATFORM)
    idf_component_register(SRCS ${WOLFCRYPT_SRCS}
                           INCLUDE_DIRS ${WOLFSSL_INCS}
                           REQUIRES esp_hw_support pthread)
    target_compile_definitions(${COMPONENT_LIB} PUBLIC WOLFSSL_USER_SETTINGS)
    target_compile_options(${COMPONENT_LIB} PRIVATE -w)
    # wolfSSL includes "FreeRTOS.h", which only PlatformIO's own compile finds
    # (it puts every include directory on every file); ESP-IDF's build, which
    # PlatformIO runs for the files CMake generates, needs to be told.
    idf_component_get_property(FREERTOS_ORIG_INCLUDE freertos ORIG_INCLUDE_PATH)
    target_include_directories(${COMPONENT_LIB} PUBLIC ${FREERTOS_ORIG_INCLUDE})
else()
    add_library(wolfssl STATIC ${WOLFCRYPT_SRCS})
    target_include_directories(wolfssl PUBLIC ${WOLFSSL_INCS})
    target_compile_definitions(wolfssl PUBLIC WOLFSSL_USER_SETTINGS)
    target_compile_options(wolfssl PRIVATE -w)
    target_link_libraries(wolfssl PUBLIC m pthread)
endif()
