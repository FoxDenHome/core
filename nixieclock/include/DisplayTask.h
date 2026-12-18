#pragma once

#include "Display.h"

#include <Arduino.h>

class DisplayTask {
public:
	// Renders into displayData and dotMask; returns whether effects may run
	virtual bool refresh() = 0;

	byte dotMask = 0;
	uint16_t displayData[9];
	bool isDirty = false;

	// The underlight; off unless a command sets it (only the flash message,
	// countdown and stopwatch take a color)
	byte red = 0, green = 0, blue = 0;
	// Sets the color from 6 hex digits at offset, if data has them
	void setColorFromInput(const byte offset, const String& data);

	// Makes this the screen shown when nothing more important is
	void select();
	void setCurrent();
	void showIfActiveOtherwiseShowSelected();

	static DisplayTask* retrieveCurrent();
	static void activateSelected();

	virtual bool isActive() const;

	static DisplayTask *standard;

protected:
	void setDisplayData(const byte offset, const uint16_t data);
	void insertTemp();
	void insert1(const byte offset, const byte data, const bool trimLeadingZero);
	bool insert2(const byte offset, const byte data, const bool trimLeadingZero);
	void showShortTime(const unsigned long timeMs, bool trimLZ);

private:
	static DisplayTask *current;
	static DisplayTask *selected;
};
