set(DENSFTP_SRCS densftp.c densftp_fs.c)

if(ESP_PLATFORM)
    idf_component_register(SRCS ${DENSFTP_SRCS}
                           INCLUDE_DIRS include
                           REQUIRES denfs wolfssh wolfssl lwip)
else()
    add_library(densftp STATIC ${DENSFTP_SRCS})
    target_include_directories(densftp PUBLIC include)
    target_compile_options(densftp PRIVATE -Wall -Wextra -Wno-unused-parameter)
    target_link_libraries(densftp PUBLIC denfs wolfssh)
endif()
