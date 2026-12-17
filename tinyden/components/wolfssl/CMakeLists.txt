# wolfCrypt from the wolfssl submodule, configured by include/user_settings.h.
# An ESP-IDF component in the firmware, a static library on Linux.
set(WC ${CMAKE_CURRENT_LIST_DIR}/wolfssl/wolfcrypt/src)
file(GLOB WOLFCRYPT_SRCS ${WC}/*.c)
# Included by other files, not built on their own
list(REMOVE_ITEM WOLFCRYPT_SRCS ${WC}/misc.c ${WC}/evp.c)
set(WOLFSSL_INCS include wolfssl)

if(ESP_PLATFORM)
    idf_component_register(SRCS ${WOLFCRYPT_SRCS}
                           INCLUDE_DIRS ${WOLFSSL_INCS}
                           REQUIRES esp_hw_support pthread)
    target_compile_definitions(${COMPONENT_LIB} PUBLIC WOLFSSL_USER_SETTINGS)
    target_compile_options(${COMPONENT_LIB} PRIVATE -w)
else()
    add_library(wolfssl STATIC ${WOLFCRYPT_SRCS})
    target_include_directories(wolfssl PUBLIC ${WOLFSSL_INCS})
    target_compile_definitions(wolfssl PUBLIC WOLFSSL_USER_SETTINGS)
    target_compile_options(wolfssl PRIVATE -w)
    target_link_libraries(wolfssl PUBLIC m pthread)
endif()
