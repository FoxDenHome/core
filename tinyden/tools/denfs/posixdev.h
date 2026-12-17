// denfs devices backed by files or block devices, and a POSIX environment.
#pragma once

#include "denfs.h"

int posixdev_open(const char *path, bool readonly, denfs_dev *out);
void posixdev_close(denfs_dev *dev);

// Log level printed to stderr (default DENFS_LOG_INFO).
extern int posix_log_level;
extern const denfs_env posix_env;
