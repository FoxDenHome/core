#include "DisplayTask.h"
#include "Display.h"
#include "temperature.h"
#include "const.h"

DisplayTask* DisplayTask::current;
DisplayTask* DisplayTask::selected;
DisplayTask* DisplayTask::standard;

void DisplayTask::select() {
	DisplayTask::selected = this;
}

void DisplayTask::setCurrent() {
	if (this == DisplayTask::current) {
		return;
	}

	DisplayTask::current = this;
	DisplayTask::current->isDirty = true;
	displayAntiPoisonOff();
}

void DisplayTask::showIfActiveOtherwiseShowSelected() {
	if (this->isActive()) {
		this->setCurrent();
	}
	else if (this == DisplayTask::current) {
		DisplayTask::selected->setCurrent();
	}
}

DisplayTask* DisplayTask::retrieveCurrent() {
	if (DisplayTask::current == DisplayTask::selected || DisplayTask::current->isActive()) {
		return DisplayTask::current;
	}
	DisplayTask::activateSelected();
	return DisplayTask::current;
}

void DisplayTask::activateSelected() {
	DisplayTask::current = DisplayTask::selected;
	DisplayTask::current->isDirty = true;
}

// Shows the outdoor temperature on the last three tubes, blank until the
// ESP8266 sent one
void DisplayTask::insertTemp() {
	const int16_t temp = temperatureGetInt();

	if (temp == INT16_MIN) {
		this->setDisplayData(6, NO_TUBES);
		this->setDisplayData(7, NO_TUBES);
		this->setDisplayData(8, NO_TUBES);
		return;
	}

	const int16_t absTemp = abs(temp);
	if (temp < 0) {
		this->dotMask |= DOT_3_UP;
	}

	if (absTemp >= 10) {
		this->setDisplayData(6, getNumber(absTemp / 10));
	} else {
		this->setDisplayData(6, NO_TUBES);
	}
	this->setDisplayData(7, getNumber(absTemp));
	this->setDisplayData(8, SYMBOL_DEGREES_C);
}

void DisplayTask::setDisplayData(const byte offset, const uint16_t data) {
	if (this->displayData[offset] == data) {
		return;
	}
	this->displayData[offset] = data;
	this->isDirty = true;
}

void DisplayTask::insert1(const byte offset, const byte data, const bool trimLeadingZero) {
	if (data == 0 && trimLeadingZero) {
		this->setDisplayData(offset, NO_TUBES);
	}
	else {
		this->setDisplayData(offset, getNumber(data));
	}
}

bool DisplayTask::insert2(const byte offset, const byte data, const bool trimLeadingZero) {
	this->insert1(offset, data / 10, trimLeadingZero);
	this->insert1(offset + 1, data, trimLeadingZero);
	return data == 0 && trimLeadingZero;
}

void DisplayTask::showShortTime(const unsigned long timeMs, bool trimLZ) {
	trimLZ = this->insert2(0, (timeMs / ONE_HOUR_IN_MS) % 100, trimLZ);
	trimLZ = this->insert2(2, (timeMs / ONE_MINUTE_IN_MS) % 60, trimLZ);
	trimLZ = this->insert2(4, (timeMs / ONE_SECOND_IN_MS) % 60, trimLZ);
	this->insert2(6, (timeMs / 10UL) % 100, trimLZ);
}

static byte hexNibble(const char c) {
	if (c <= '9') {
		return c - '0';
	}
	return (c | 0x20) - 'a' + 10;
}

static byte hexInputToByte(const byte offset, const String& data) {
	return (hexNibble(data[offset]) << 4) | hexNibble(data[offset + 1]);
}

void DisplayTask::setColorFromInput(const byte offset, const String& data) {
	if (data.length() < (unsigned int)offset + 6) {
		return;
	}
	this->red = hexInputToByte(offset, data);
	this->green = hexInputToByte(offset + 2, data);
	this->blue = hexInputToByte(offset + 4, data);
}

bool DisplayTask::isActive() const {
	return true;
}
