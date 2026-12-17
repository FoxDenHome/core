#pragma once

#include <stdint.h>

void forceReset();

// Resets into the bootloader (see reset.cpp); does not return
void resetToBootloader();

// Length and CRC-32 of this firmware's image in flash, as the ESP8266
// computes them over the image it carries (^V)
void imageInfoInit();
extern uint32_t imageLength;
extern uint32_t imageCRC;
