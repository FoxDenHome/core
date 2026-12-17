#pragma once

//#define CLOCK_TRIM_HOURS
#define EFFECT_SPEED 200000UL
#define ANTI_POISON_DELAY 200000UL
#define DISPLAY_RENDER_STEP 20

// The ESP8266 sits on UART0 (the board's slide switch on RXD0/TXD0), which is
// where the bootloader listens, so it can flash this firmware (^B). Serial3
// (pins 14/15) is left as a debug port.
#define HOST_SERIAL Serial3
#define WIFI_SERIAL Serial

#undef ENABLE_ESPPROXY
