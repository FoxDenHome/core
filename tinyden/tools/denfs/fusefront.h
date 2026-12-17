#pragma once
#include <stdbool.h>

#include "denfs.h"

// Runs until unmounted; unmounts fs (with a final commit) on the way out.
int fuse_front_main(denfs *fs, const char *mountpoint, bool foreground, bool readonly);
