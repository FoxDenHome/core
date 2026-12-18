#include <Arduino.h>
#include <EEPROM.h>

#include <avr/wdt.h>

#include "reset.h"
#include "const.h"
#include "serial.h"
#include "Display.h"
#include "variables.h"

void setup() {
	MCUSR = 0;
	wdt_disable();

	pinMode(PIN_DISPLAY_LATCH, OUTPUT);
	digitalWrite(PIN_DISPLAY_LATCH, LOW);

	pinMode(PIN_LED_RED, OUTPUT);
	pinMode(PIN_LED_GREEN, OUTPUT);
	pinMode(PIN_LED_BLUE, OUTPUT);
	digitalWrite(PIN_LED_RED, LOW);
	digitalWrite(PIN_LED_GREEN, LOW);
	digitalWrite(PIN_LED_BLUE, LOW);

	pinMode(PIN_BUZZER, OUTPUT);
	digitalWrite(PIN_BUZZER, LOW);

	delay(100);

	imageInfoInit();

	serialInit();
	displayInit();

	randomSeed(analogRead(A4));

	DisplayEffect loadEffect;
	EEPROM.get(EEPROM_STORAGE_CURRENT_EFFECT, loadEffect);
	if (loadEffect < NONE || loadEffect >= FIRST_INVALID) {
		loadEffect = SLOT_MACHINE;
	}
	currentEffect = loadEffect;

	DisplayTask::standard = &displayClock;
	displayClock.select();
	DisplayTask::activateSelected();

	// Tells the ESP8266 the clock (re)started and lost its time and
	// temperature: it asks ^V and sends them again (on_ready)
	serialSend(F("$R"));

	wdt_enable(WDTO_250MS);
}

void loop() {
	wdt_reset();

	displayClock.tick();
	displayLoop();
	serialLoop();
}
