#pragma once

#include "DisplayTask.h"

class DisplayTask_Countdown : public DisplayTask {
public:
	DisplayTask_Countdown();

	void reset();
	void pause();
	void resume();
	void start();

	bool refresh() override;
	unsigned long timeReset = 10000;

protected:
	bool isActive() const override;

private:
	bool running = false;
	unsigned long time = 0;
	unsigned long lastCall = 0;
	unsigned long idleTime = 0;
};
