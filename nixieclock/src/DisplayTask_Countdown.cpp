#include "DisplayTask_Countdown.h"
#include "Display.h"

#define COUNTDOWN_IDLE_TIME (30UL * 1000UL)

DisplayTask_Countdown::DisplayTask_Countdown() {
	this->dotMask = DOT_1_UP | DOT_2_UP | DOT_3_DOWN;
	this->reset();
}

bool DisplayTask_Countdown::isActive() const {
	return this->running || this->time != this->timeReset;
}

bool DisplayTask_Countdown::refresh() {
	if (this->running) {
		const unsigned long curMillis = millis();
		const unsigned long milliDiff = curMillis - this->lastCall;
		if (this->time > milliDiff) {
			this->time -= milliDiff;
		}
		else {
			this->time = 0;
		}
		this->lastCall = curMillis;

		// Done: blinks zeros for a while, then goes back to the selected screen
		if (this->time == 0) {
			this->idleTime += milliDiff;
			if (this->idleTime >= COUNTDOWN_IDLE_TIME) {
				this->reset();
			}

			const uint16_t osym = ((curMillis / 1000UL) % 2) ? NO_TUBES : getNumber(0);
			for (byte i = 0; i < 8; i++) {
				this->setDisplayData(i, osym);
			}
			return this->running;
		}
	}

	showShortTime(this->time, true);
	return !this->running;
}

void DisplayTask_Countdown::reset() {
	this->time = this->timeReset;
	this->running = false;
	this->idleTime = 0;
}

void DisplayTask_Countdown::pause() {
	this->running = false;
	this->idleTime = 0;
}

void DisplayTask_Countdown::resume() {
	if (!this->running) {
		this->lastCall = millis();
	}
	this->running = true;
	this->idleTime = 0;
}

void DisplayTask_Countdown::start() {
	this->time = this->timeReset;
	this->lastCall = millis();
	this->running = true;
	this->idleTime = 0;
}
