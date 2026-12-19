# wolfSSH (fetched, see cmake/deps.cmake). Settings come from wolfssl's
# user_settings.h; file access goes through densftp's myFilesystem.h.
include(${CMAKE_CURRENT_LIST_DIR}/../../cmake/deps.cmake)
td_fetch(wolfssh ${TD_WOLFSSH_REF} WOLFSSH_DIR)
file(GLOB WOLFSSH_SRCS ${WOLFSSH_DIR}/src/*.c)
set(WOLFSSH_INCS ${WOLFSSH_DIR} ${CMAKE_CURRENT_LIST_DIR}/../densftp/include)

if(ESP_PLATFORM)
    idf_component_register(SRCS ${WOLFSSH_SRCS}
                           INCLUDE_DIRS ${WOLFSSH_INCS}
                           REQUIRES wolfssl)
    target_compile_options(${COMPONENT_LIB} PRIVATE -w)
else()
    add_library(wolfssh STATIC ${WOLFSSH_SRCS})
    target_include_directories(wolfssh PUBLIC ${WOLFSSH_INCS})
    target_compile_options(wolfssh PRIVATE -w)
    target_link_libraries(wolfssh PUBLIC wolfssl)
endif()
