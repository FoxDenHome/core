cmake_minimum_required(VERSION 3.16)
project(denfs-tools C)

set(CMAKE_C_STANDARD 11)
add_compile_definitions(_GNU_SOURCE _FILE_OFFSET_BITS=64)
add_compile_options(-Wall -Wextra -Wno-unused-parameter)

option(DENFS_SANITIZE "Build with ASan and UBSan" OFF)
if(DENFS_SANITIZE)
    add_compile_options(-fsanitize=address,undefined -fno-omit-frame-pointer)
    add_link_options(-fsanitize=address,undefined)
endif()

add_subdirectory(../../components/denfs denfs-lib)

add_library(denfs-posix STATIC posixdev.c)
target_link_libraries(denfs-posix PUBLIC denfs)
target_include_directories(denfs-posix PUBLIC .)

find_package(PkgConfig)
if(PKG_CONFIG_FOUND)
    pkg_check_modules(FUSE3 IMPORTED_TARGET fuse3)
endif()
if(NOT FUSE3_FOUND)
    message(STATUS "fuse3 not found: denfs is built without the mount command")
endif()

add_executable(denfs-tool main.c)
set_target_properties(denfs-tool PROPERTIES OUTPUT_NAME denfs)
target_link_libraries(denfs-tool denfs-posix)
if(FUSE3_FOUND)
    target_sources(denfs-tool PRIVATE fuse.c)
    target_compile_definitions(denfs-tool PRIVATE DENFS_HAVE_FUSE)
    target_link_libraries(denfs-tool PkgConfig::FUSE3)
endif()

enable_testing()
add_executable(denfs-test ../../tests/test_denfs.c)
target_link_libraries(denfs-test denfs-posix)
add_test(NAME denfs-test COMMAND denfs-test)

# denfs-sftpd: the firmware's SFTP server on Linux, for testing with real SSH
# clients. Builds wolfSSL and wolfSSH from the submodules
# (git submodule update --init) with the firmware's settings.
if(EXISTS ${CMAKE_CURRENT_LIST_DIR}/../../components/wolfssh/wolfssh/src/ssh.c)
    add_subdirectory(../../components/wolfssl wolfssl-lib)
    add_subdirectory(../../components/wolfssh wolfssh-lib)
    add_subdirectory(../../components/densftp densftp-lib)
    add_executable(denfs-sftpd sftpd.c)
    target_link_libraries(denfs-sftpd denfs-posix densftp)
else()
    message(STATUS "wolfSSH submodule missing: not building denfs-sftpd")
endif()
