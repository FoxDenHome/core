#pragma once

#include <stdbool.h>
#include <stdint.h>

#include "densftp.h"

#define DSF_MAX_FDS 32
#define DSF_USER_MAX 64

typedef struct dsf_handle {
    bool used;
    bool written;
    uint32_t mount_id; // mount the handle was opened on
    uint64_t ino;
} dsf_handle;

typedef struct dsf_session {
    char user[DSF_USER_MAX]; // set once authenticated
    bool home;               // confined to /<user>
    dsf_handle fds[DSF_MAX_FDS];
} dsf_session;

extern densftp_config dsf_cfg;
extern densftp_ops dsf_ops;

void dsf_log(int level, const char *fmt, ...) __attribute__((format(printf, 2, 3)));
// Release every handle the session still holds (connection gone).
void dsf_session_close_all(dsf_session *s);
// Create the user's home directory if needed.
int dsf_session_setup(dsf_session *s);
