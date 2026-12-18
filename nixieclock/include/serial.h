#pragma once

#include <Arduino.h>

// The ESP8266, on UART0 (the board's slide switch on RXD0/TXD0), which is
// where the bootloader listens, so it can flash this firmware (^B).
// Commands are ^<command><arguments>\n; replies are ^$<command><reply>\r\n.
void serialInit();
void serialLoop();
void serialSend(const __FlashStringHelper *text);
