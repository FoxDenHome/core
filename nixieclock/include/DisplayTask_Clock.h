#pragma once

#include "DisplayTask.h"

class DisplayTask_Clock : public DisplayTask {
public:
	bool refresh() override;

	// Sets the time of day; the clock keeps it from then on with millis()
	void setTime(const byte h, const byte m, const byte s);
	// Keeps the time going, also while another screen is shown
	void tick();

private:
	bool timeSet = false;
	// Seconds since midnight, as of lastTick
	unsigned long secondOfDay = 0;
	unsigned long lastTick = 0;
	unsigned long lastSChange = 0;
	byte h, m, s;
};
