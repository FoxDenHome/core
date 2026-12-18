#include "DisplayTask_Stopwatch.h"
#include "Display.h"

DisplayTask_Stopwatch::DisplayTask_Stopwatch() {
	this->dotMask = DOT_1_UP | DOT_1_DOWN | DOT_2_UP | DOT_2_DOWN | DOT_3_DOWN;
	this->reset();
}

bool DisplayTask_Stopwatch::isActive() const {
	return this->time > 0 || this->running;
}

bool DisplayTask_Stopwatch::refresh() {
	if (this->running) {
		const unsigned long curMillis = millis();
		this->time += curMillis - this->lastCall;
		this->lastCall = curMillis;
	}

	showShortTime(this->time, false);
	return !this->running;
}

void DisplayTask_Stopwatch::reset() {
	this->time = 0;
	this->running = false;
}

void DisplayTask_Stopwatch::pause() {
	this->running = false;
}

void DisplayTask_Stopwatch::resume() {
	if (!this->running) {
		this->lastCall = millis();
	}
	this->running = true;
}

void DisplayTask_Stopwatch::start() {
	this->time = 0;
	this->lastCall = millis();
	this->running = true;
}
