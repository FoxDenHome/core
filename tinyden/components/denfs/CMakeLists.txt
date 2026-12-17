set(DENFS_SRCS
    src/alloc.c
    src/btree.c
    src/fsck.c
    src/inode.c
    src/io.c
    src/node.c
    src/scrub.c
    src/super.c
    src/xxhash.c)

if(ESP_PLATFORM)
    idf_component_register(SRCS ${DENFS_SRCS}
                           INCLUDE_DIRS include
                           PRIV_INCLUDE_DIRS src)
else()
    add_library(denfs STATIC ${DENFS_SRCS})
    target_include_directories(denfs PUBLIC include PRIVATE src)
    target_compile_options(denfs PRIVATE -Wall -Wextra -Wno-unused-parameter)
endif()
