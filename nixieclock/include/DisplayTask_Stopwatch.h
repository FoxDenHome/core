#pragma once

#include "DisplayTask.h"

class DisplayTask_Stopwatch : public DisplayTask {
public:
	DisplayTask_Stopwatch();

	bool refresh() override;

	void pause();
	void resume();
	void reset();
	void start();

protected:
	bool isActive() const override;

private:
	bool running = false;
	unsigned long time = 0;
	unsigned long lastCall = 0;
};
