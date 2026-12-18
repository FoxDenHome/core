#pragma once

#include "Display.h"

/********************/
/* PIN DEFINITIONS  */
/********************/
// Passes data from SPI chip to display while HIGH (pulled LOW during SPI write)
#define PIN_DISPLAY_LATCH 10

// Piezo buzzer pin, held LOW (silent)
#define PIN_BUZZER 2

#define PIN_LED_RED 9
#define PIN_LED_GREEN 6
#define PIN_LED_BLUE 3

/*******************/
/* EEPROM LOCATORS */
/*******************/
// The effect is all the EEPROM holds. It stays where older firmware put it,
// after colors and settings that are gone.
#define EEPROM_STORAGE_CURRENT_EFFECT 17

/*******************/
/* OTHER CONSTANTS */
/*******************/
const unsigned long ONE_SECOND_IN_MS = 1000UL;
const unsigned long ONE_MINUTE_IN_MS = ONE_SECOND_IN_MS * 60UL;
const unsigned long ONE_HOUR_IN_MS = ONE_MINUTE_IN_MS * 60UL;
