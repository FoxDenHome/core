#include <SPI.h>

#include "Display.h"
#include "DisplayTask.h"
#include "const.h"

static unsigned long antiPoisonLeft = 0;
static unsigned long lastDisplayRender = 0;

static volatile uint16_t displayData[9] = { 0, 0, 0, 0, 0, 0, 0, 0, 0 };

static volatile unsigned long dataIsTransitioning[9] = { 0, 0, 0, 0, 0, 0, 0, 0, 0 };

static volatile byte dotMask = 0;
static volatile bool allowEffects = false;

volatile DisplayEffect currentEffect = SLOT_MACHINE;

//   Number      Tube
// [456789DU] [333333DD]
// [67890123] [22223333]
// [89012345] [11222222]
// [01234567] [11111111]
#define SPI_3TUBE_XFER(A, B, C, DOTOFF) { \
	t1 = displayData[A]; \
	t2 = displayData[B]; \
	t3 = displayData[C]; \
	SPI.transfer(t3 >> 4 | ((dotMask >> DOTOFF) & 0x3) << 6); \
	SPI.transfer(t2 >> 6 | t3 << 4); \
	SPI.transfer(t1 >> 8 | t2 << 2); \
	SPI.transfer(t1); \
}

static void displayDriverRefresh() {
	uint16_t t1, t2, t3;

	SPI.beginTransaction(SPISettings(4000000, MSBFIRST, SPI_MODE2));
	digitalWrite(PIN_DISPLAY_LATCH, LOW);
	SPI_3TUBE_XFER(6, 7, 8, 4);
	SPI_3TUBE_XFER(3, 4, 5, 2);
	SPI_3TUBE_XFER(0, 1, 2, 0);
	digitalWrite(PIN_DISPLAY_LATCH, HIGH);
	SPI.endTransaction();
}

void displayAntiPoisonOff() {
	antiPoisonLeft = 0;
}

void displayAntiPoison(const unsigned long count) {
	if (count < 1) {
		return;
	}

	const unsigned long newLeft = (ANTI_POISON_DELAY * 10UL * count) - 1UL;
	if (newLeft > antiPoisonLeft) {
		antiPoisonLeft = newLeft;
	}
}

static void renderSendToNixies(const bool isDirty) {
	static bool hasEffects = false;
	static uint16_t dataToDisplayTransitionEnd[9] = { NO_TUBES, NO_TUBES, NO_TUBES, NO_TUBES, NO_TUBES };
	static uint16_t dataToDisplayPrevious[9] = { NO_TUBES, NO_TUBES, NO_TUBES, NO_TUBES, NO_TUBES };
	static unsigned long lastCallMicros = 0;
	const unsigned long curMicros = micros();
	const unsigned long lastCallDelta = curMicros - lastCallMicros;

	const bool effectsOn = allowEffects && currentEffect != NONE;

	if (!isDirty && !hasEffects) {
		return;
	}

	bool needsRender = isDirty;
	hasEffects = false;

	for (byte i = 0; i < 9; i++) {
		const uint16_t cur = displayData[i];
		if (isDirty && dataToDisplayTransitionEnd[i] != cur) {
			dataToDisplayPrevious[i] = dataToDisplayTransitionEnd[i];
			dataToDisplayTransitionEnd[i] = cur;
			if (effectsOn) {
				dataIsTransitioning[i] = EFFECT_SPEED + lastCallDelta;
			}
		}

		if (!effectsOn) {
			continue;
		}

		uint16_t effectDo = cur;
		const uint16_t old = dataToDisplayPrevious[i];
		const unsigned long tubeTrans = dataIsTransitioning[i];
		if (tubeTrans > lastCallDelta) {
			const unsigned long transitionLeft = tubeTrans / (EFFECT_SPEED / 100UL);
			if (currentEffect == SLOT_MACHINE) {
				effectDo = getNumber(dataToDisplayTransitionEnd[i] + (transitionLeft / 10UL));
			} else if (currentEffect == TRANSITION) {
				effectDo = ((curMicros % 10UL) > (transitionLeft / 10UL)) ? cur : old;
			}
			dataIsTransitioning[i] -= lastCallDelta;
			hasEffects = true;
		}
		else if (tubeTrans > 0) {
			effectDo = dataToDisplayTransitionEnd[i];
			dataIsTransitioning[i] = 0;
		}

		if (effectDo != cur) {
			needsRender = true;
			displayData[i] = effectDo;
		}
	}

	if (needsRender) {
		displayDriverRefresh();
	}
	lastCallMicros = curMicros;
}

static void renderNixies() {
	static byte oldAntiPoisonIdx = 255;
	static uint16_t antiPoisonTable[9] = { 0, 0, 0, 0, 0, 0, 0, 0, 0 };

	bool isDirty = false;

	static byte redOld = 0, greenOld = 0, blueOld = 0;

	static byte redPrevious = 0, greenPrevious = 0, bluePrevious = 0;
	static unsigned long colorTransProg = 0;

	const unsigned long curMicros = micros();
	static unsigned long lastCallMicros = 0;
	const unsigned long lastCallDelta = curMicros - lastCallMicros;

	if (antiPoisonLeft) {
		allowEffects = false;
		const byte idx = 9 - ((antiPoisonLeft / ANTI_POISON_DELAY) % 10);
		if (idx != oldAntiPoisonIdx) {
			for (byte i = 0; i < 9; i++) {
				if (antiPoisonTable[i] == ALL_TUBES) {
					antiPoisonTable[i] = 0;
				}
				byte randNbr = random(0, 10);
				while (antiPoisonTable[i] & (1 << randNbr)) {
					if (++randNbr > 9) {
						randNbr = 0;
					}
				}
				const uint16_t nbrTube = (1 << randNbr);
				antiPoisonTable[i] |= nbrTube;
				displayData[i] = nbrTube;
				dataIsTransitioning[i] = 0;
			}
			oldAntiPoisonIdx = idx;
			isDirty = true;
		}
		if (lastCallDelta >= antiPoisonLeft) {
			antiPoisonLeft = 0;
		}
		else {
			antiPoisonLeft -= lastCallDelta;
		}

		dotMask = DOT_1_DOWN | DOT_1_UP | DOT_2_DOWN | DOT_2_UP | DOT_3_DOWN | DOT_3_UP;
	}
	else {
		DisplayTask* dt_current = DisplayTask::retrieveCurrent();
		allowEffects = dt_current->refresh();

		if (currentEffect != NONE) {
			byte redNow = redOld, greenNow = greenOld, blueNow = blueOld;

			if (colorTransProg > lastCallDelta && allowEffects) {
				colorTransProg -= lastCallDelta;
				const byte colorProgDivider = EFFECT_SPEED / colorTransProg;
				redNow = redOld + (redPrevious - redOld) / colorProgDivider;
				greenNow = greenOld + (greenPrevious - greenOld) / colorProgDivider;
				blueNow = blueOld + (bluePrevious - blueOld) / colorProgDivider;
				analogWrite(PIN_LED_RED, redNow);
				analogWrite(PIN_LED_GREEN, greenNow);
				analogWrite(PIN_LED_BLUE, blueNow);
			}
			else if (colorTransProg > 0) {
				colorTransProg = 0;
				analogWrite(PIN_LED_RED, redNow);
				analogWrite(PIN_LED_GREEN, greenNow);
				analogWrite(PIN_LED_BLUE, blueNow);
			}

			if (dt_current->red != redOld || dt_current->green != greenOld || dt_current->blue != blueOld) {
				redPrevious = redNow;
				redOld = dt_current->red;
				greenPrevious = greenNow;
				greenOld = dt_current->green;
				bluePrevious = blueNow;
				blueOld = dt_current->blue;
				colorTransProg = EFFECT_SPEED;
			}
		}
		else {
			if (dt_current->red != redOld) {
				redOld = dt_current->red;
				analogWrite(PIN_LED_RED, redOld);
			}
			if (dt_current->green != greenOld) {
				greenOld = dt_current->green;
				analogWrite(PIN_LED_GREEN, greenOld);
			}
			if (dt_current->blue != blueOld) {
				blueOld = dt_current->blue;
				analogWrite(PIN_LED_BLUE, blueOld);
			}
		}

		isDirty = (dotMask != dt_current->dotMask) || dt_current->isDirty;
		if (isDirty) {
			dotMask = dt_current->dotMask;

			for (byte i = 0; i < 9; i++) {
				displayData[i] = dt_current->displayData[i];
			}

			dt_current->isDirty = false;
		}
	}

	renderSendToNixies(isDirty);

	lastCallMicros = curMicros;
}

void displayInit() {
	SPI.begin();
}

void displayLoop() {
	const unsigned long curMicros = micros();
	if ((curMicros - lastDisplayRender) >= (DISPLAY_RENDER_STEP * 33UL)) {
		renderNixies();
		lastDisplayRender = curMicros;
		return;
	}
	renderSendToNixies(false);
}
