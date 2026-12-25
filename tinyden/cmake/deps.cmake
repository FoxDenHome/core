# Third-party sources that tinyden compiles itself: fetched from GitHub
# when first needed, into .deps/<name>-<ref>/ (one directory per version, so
# bumping a ref fetches it anew). Renovate bumps the refs.

# renovate: datasource=github-tags depName=wolfSSL/wolfssl versioning=regex:^v(?<major>\d+)\.(?<minor>\d+)\.(?<patch>\d+)-stable$
set(TD_WOLFSSL_REF v5.9.6-stable)
# A commit on master until a release has chacha20-poly1305 and the SFTP
# server fixes since v1.6.0-stable; then a -stable tag, like wolfSSL.
# renovate: datasource=git-refs depName=wolfSSL/wolfssh packageName=https://github.com/wolfSSL/wolfssh branch=master
set(TD_WOLFSSH_REF 15483122a8e18c17d42efa8a145bdf345c1523a7)

set(TD_DEPS_DIR ${CMAKE_CURRENT_LIST_DIR}/../.deps)

# td_fetch(<repo> <ref> <var>): sets <var> to the source tree of
# github.com/wolfSSL/<repo> at <ref> (a tag or a commit), fetching it if it
# isn't there yet. Works in script mode too, where ESP-IDF first reads
# components' CMakeLists.
function(td_fetch repo ref var)
    get_filename_component(deps ${TD_DEPS_DIR} ABSOLUTE)
    set(dir ${deps}/${repo}-${ref})
    if(NOT EXISTS ${dir}/.complete)
        set(tmp ${deps}/.tmp-${repo}-${ref})
        file(REMOVE_RECURSE ${dir} ${tmp})
        file(MAKE_DIRECTORY ${tmp})
        set(url https://github.com/wolfSSL/${repo}/archive/${ref}.tar.gz)
        message(STATUS "Fetching ${url}")
        file(DOWNLOAD ${url} ${tmp}/src.tar.gz STATUS status TLS_VERIFY ON)
        list(GET status 0 code)
        if(NOT code EQUAL 0)
            list(GET status 1 msg)
            message(FATAL_ERROR "fetching ${url} failed: ${msg}")
        endif()
        file(ARCHIVE_EXTRACT INPUT ${tmp}/src.tar.gz DESTINATION ${tmp}/x)
        # GitHub's archives hold one top directory, named after the ref
        file(GLOB top LIST_DIRECTORIES true ${tmp}/x/*)
        file(RENAME ${top} ${dir})
        file(REMOVE_RECURSE ${tmp})
        file(TOUCH ${dir}/.complete)
    endif()
    set(${var} ${dir} PARENT_SCOPE)
endfunction()
