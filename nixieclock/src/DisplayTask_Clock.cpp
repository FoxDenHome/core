#include "DisplayTask_Clock.h"
#include "Display.h"
#include "const.h"

#define SECONDS_PER_DAY (24UL * 60UL * 60UL)

void DisplayTask_Clock::setTime(const byte h, const byte m, const byte s) {
	this->secondOfDay = (h * 60UL + m) * 60UL + s;
	this->lastTick = millis();
	this->timeSet = true;
}

void DisplayTask_Clock::tick() {
	// In whole seconds, so millis() wrapping around doesn't matter
	const unsigned long elapsed = (millis() - this->lastTick) / ONE_SECOND_IN_MS;
	if (elapsed == 0) {
		return;
	}
	this->lastTick += elapsed * ONE_SECOND_IN_MS;
	this->secondOfDay = (this->secondOfDay + elapsed) % SECONDS_PER_DAY;
}

bool DisplayTask_Clock::refresh() {
	const unsigned long curMillis = millis();

	// There is no RTC: the time comes from the ESP8266 (^T), and until it
	// does, the time's tubes stay dark
	if (!this->timeSet) {
		for (byte i = 0; i < 6; i++) {
			this->setDisplayData(i, NO_TUBES);
		}
		this->dotMask = 0;
		this->insertTemp();
		return true;
	}

	const byte h = this->secondOfDay / 3600UL;
	const byte m = (this->secondOfDay / 60UL) % 60;
	const byte s = this->secondOfDay % 60;

	if (this->s != s || this->m != m || this->h != h) {
		lastSChange = curMillis;
		if (h < 4) {
			if (s % 5 == 2) {
				displayAntiPoison(1);
			}
		}
		else if (s == 2 && m % 10 == 2) {
			displayAntiPoison(2);
		}
	}

	this->h = h;
	this->m = m;
	this->s = s;

	// The colons are lit for the first half of every second
	if ((curMillis - lastSChange) < 500UL) {
		this->dotMask = DOT_1_UP | DOT_1_DOWN | DOT_2_UP | DOT_2_DOWN;
	}
	else {
		this->dotMask = 0;
	}

	this->insertTemp();

	insert2(0, h, false);
	insert2(2, m, false);
	insert2(4, s, false);

	return true;
}
