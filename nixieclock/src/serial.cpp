#include <Arduino.h>
#include <EEPROM.h>

#include "serial.h"
#include "const.h"
#include "reset.h"
#include "temperature.h"
#include "variables.h"

#define CMD_SERIAL Serial
#define MAX_ARGUMENTS 100

enum CommandState : byte {
	LOOKING_FOR_START,
	LOOKING_FOR_COMMAND,
	LOOKING_FOR_END,
};

static CommandState state = LOOKING_FOR_START;
static char command;
static String buffer;

void serialInit() {
	buffer.reserve(MAX_ARGUMENTS + 1);
	CMD_SERIAL.begin(115200);
}

void serialSend(const __FlashStringHelper *text) {
	CMD_SERIAL.print('^');
	CMD_SERIAL.print(text);
	CMD_SERIAL.print(F("\r\n"));
}

template<typename T> static void reply(const T text) {
	CMD_SERIAL.print(F("^$"));
	CMD_SERIAL.print(command);
	CMD_SERIAL.print(text);
	CMD_SERIAL.print(F("\r\n"));
}

static bool requireLength(const unsigned int length) {
	if (buffer.length() >= length) {
		return true;
	}
	reply(F("BAD Invalid length"));
	return false;
}

static void handle() {
	switch (command) {
		// T HH II SS [...]
		// H = Hours, I = Minutes, S = Seconds (ALL Dec)
		// Sets the time on the clock; it has no RTC, so it shows no time until this.
		// Anything after the seconds (the ESP8266 sends the date) is ignored
		// ^T175630
	case 'T': {
		if (!requireLength(6)) {
			break;
		}
		const long h = buffer.substring(0, 2).toInt();
		const long m = buffer.substring(2, 4).toInt();
		const long s = buffer.substring(4, 6).toInt();
		if (h < 0 || h > 23 || m < 0 || m > 59 || s < 0 || s > 59) {
			reply(F("BAD Invalid time"));
			break;
		}
		displayClock.setTime(h, m, s);
		reply(F("OK"));
		break;
	}
		// S D[...]
		// Sets the outdoor temperature in deg C (Dec, may have decimals)
		// ^S23.5
	case 'S':
		if (!requireLength(1)) {
			break;
		}
		temperatureSet(buffer.toFloat());
		reply(F("OK"));
		break;
		// ? X
		// Selects the screen shown when no countdown, stopwatch or flash message is
		//     T = Time
		//     S = Temperature
		//     W = Stopwatch
		//     C = Countdown
		//     _ = the selected one, dismissing a countdown, stopwatch or flash message
		// ^?T
	case '?':
		if (!requireLength(1)) {
			break;
		}
		switch (buffer[0]) {
		case 'T':
			displayClock.select();
			break;
		case 'S':
			displayTemp.select();
			break;
		case 'W':
			displayStopwatch.select();
			break;
		case 'C':
			displayCountdown.select();
			break;
		case '_':
			break;
		default:
			reply(F("BAD Invalid screen"));
			return;
		}
		DisplayTask::activateSelected();
		reply(F("OK"));
		break;
		// V
		// Reports the length (Dec) and CRC-32 (Hex) of the firmware image in flash.
		// The ESP8266 compares them with the image it carries to decide whether to flash it
		// ^V
	case 'V': {
		char info[24];
		snprintf_P(info, sizeof(info), PSTR("OK %lu %08lx"), imageLength, imageCRC);
		reply(info);
		break;
	}
		// B
		// Resets into the bootloader, for the ESP8266 to flash a new firmware over STK500v2
		// ^B
	case 'B':
		reply(F("OK"));
		CMD_SERIAL.flush();
		resetToBootloader();
		break;
		// P [CC]
		// C = Count (Dec)
		// Performs an anti poisoning routine <C> times, or stops it without <C>
		// ^P04
		// ^P
	case 'P':
		if (buffer.length() < 2) {
			displayAntiPoisonOff();
		}
		else {
			displayAntiPoison(buffer.substring(0, 2).toInt());
		}
		reply(F("OK"));
		break;
		// F [MMMMMMMM DDD NNNNNNNNN [RR GG BB]]
		// M = milliseconds (Dec), D = dots (see DisplayTask_Flash.cpp) to show the message, N = Nixie message (Str), R = Red (Hex), G = Green (Hex), B = Blue (Hex)
		// Shows a "flash"/"alert" message on the clock (will show this message instead of the time for <M> milliseconds)
		// If sent without any parameters, resets current flash message and goes back to the previous screen
		// ^F000010002131337 *012
	case 'F':
		if (buffer.length() < 1) {
			displayFlash.duration = 0;
			reply(F("OK"));
			break;
		}
		if (!requireLength(20)) {
			break;
		}
		displayFlash.setDataFromSerial(buffer);
		reply(F("OK"));
		break;
		// C C [MMMMMMMM [RR GG BB]]
		// C = subcommand, M = Time in ms (Dec), R = Red (Hex), G = Green (Hex), B = Blue (Hex)
		// Controls the countdown. R for reset/disable, P for pause, U for un-pause, S for start/restart,
		// N for no-op (just set configuration)
		// ^CS00010000
		// ^CR
	case 'C':
		if (!requireLength(1)) {
			break;
		}
		if (buffer.length() >= 9) {
			displayCountdown.timeReset = buffer.substring(1, 9).toInt();
		}
		displayCountdown.setColorFromInput(9, buffer);
		switch (buffer[0]) {
		case 'R':
			displayCountdown.reset();
			break;
		case 'P':
			displayCountdown.pause();
			break;
		case 'U':
			displayCountdown.resume();
			break;
		case 'S':
			displayCountdown.start();
			break;
		case 'N':
			break;
		default:
			reply(F("BAD Invalid C"));
			return;
		}
		displayCountdown.showIfActiveOtherwiseShowSelected();
		reply(F("OK"));
		break;
		// W C [RR GG BB]
		// C = subcommand, R = Red (Hex), G = Green (Hex), B = Blue (Hex)
		// Controls the stopwatch. R for reset/disable, P for pause, U for un-pause, S for start/restart, N for no-op
		// ^WS
		// ^WR
	case 'W':
		if (!requireLength(1)) {
			break;
		}
		displayStopwatch.setColorFromInput(1, buffer);
		switch (buffer[0]) {
		case 'R':
			displayStopwatch.reset();
			break;
		case 'P':
			displayStopwatch.pause();
			break;
		case 'U':
			displayStopwatch.resume();
			break;
		case 'S':
			displayStopwatch.start();
			break;
		case 'N':
			break;
		default:
			reply(F("BAD Invalid C"));
			return;
		}
		displayStopwatch.showIfActiveOtherwiseShowSelected();
		reply(F("OK"));
		break;
		// E X
		// Sets the effect when digits change: 0 = none, 1 = slot machine, 2 = cross-fade
		// ^E1
	case 'E': {
		if (!requireLength(1)) {
			break;
		}
		const DisplayEffect effect = (DisplayEffect)(buffer[0] - '0');
		if (effect < NONE || effect >= FIRST_INVALID) {
			reply(F("BAD Invalid effect"));
			break;
		}
		currentEffect = effect;
		EEPROM.put(EEPROM_STORAGE_CURRENT_EFFECT, effect);
		reply(F("OK"));
		break;
	}
	default:
		reply(F("BAD Invalid command"));
		break;
	}
}

void serialLoop() {
	while (CMD_SERIAL.available()) {
		const char data = CMD_SERIAL.read();

		if (data == '\r' || data == '\t') {
			continue;
		}

		if (data == '^') {
			state = LOOKING_FOR_COMMAND;
			buffer = "";
			continue;
		}

		switch (state) {
		case LOOKING_FOR_START:
			break;
		case LOOKING_FOR_COMMAND:
			command = data;
			state = LOOKING_FOR_END;
			break;
		case LOOKING_FOR_END:
			if (data == '\n') {
				handle();
				state = LOOKING_FOR_START;
				break;
			}
			buffer += data;
			if (buffer.length() > MAX_ARGUMENTS) {
				state = LOOKING_FOR_START;
			}
			break;
		}
	}
}
