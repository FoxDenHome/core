#include "reset.h"
#include <avr/wdt.h>
#include <avr/boot.h>
#include <avr/pgmspace.h>
#include <Arduino.h>

static void __attribute__((noreturn)) forceReset() {
	MCUSR = 0;
	wdt_disable();

	// Get the watchdog stuck to force a reset!
	wdt_enable(WDTO_15MS);
	while (1) {
		delay(10);
	}
}

// The Mega's stk500v2 bootloader runs on any reset except the watchdog's
// (it jumps straight to the application then), and there is no wire from the
// ESP8266 to RESET. So ^B leaves this magic in RAM that no reset clears and
// lets the watchdog reset the chip: the bootloader hands over to us,
// bootloaderJump() below sees the magic before anything else runs and jumps
// into the bootloader, with every peripheral in its reset state and MCUSR
// clear (so it doesn't hand back), where it waits for the ESP8266.
#define BOOTLOADER_MAGIC 0xB007F0C5UL
static volatile uint32_t bootloaderMagic __attribute__((section(".noinit")));

void resetToBootloader() {
	bootloaderMagic = BOOTLOADER_MAGIC;
	forceReset();
}

static void __attribute__((noreturn, noinline)) jumpToBootloader() {
	MCUSR = 0;
	wdt_disable();
	// The boot section's size is in the high fuse's BOOTSZ bits (8 KiB on a
	// stock Mega 2560: 0x3E000)
	const uint8_t bootsz = (boot_lock_fuse_bits_get(GET_HIGH_FUSE_BITS) >> 1) & 0x03;
	const uint32_t bootWords = 512UL << (3 - bootsz);
	const uint32_t start = (FLASHEND + 1UL) / 2 - bootWords;
	EIND = start >> 16;
	asm volatile("eijmp" :: "z"((uint16_t)start));
	while (1) {}
}

// The firmware only runs after a watchdog reset of its own. After a power-on
// the bootloader runs first and hears whatever the ESP8266 prints while it
// boots on the same UART; the state it hands over then left SPI unable to
// reach the tubes (they kept their power-on pattern) until the next restart.
// The bootloader doesn't say how it was started (it clears MCUSR), so every
// start resets once: a reset puts every register and pin back to its default,
// and after a watchdog reset the bootloader jumps straight here. This magic,
// in RAM no reset clears, marks the second start.
#define CLEAN_START_MAGIC 0xC1EA57A7UL
// volatile: nothing in the program reads a magic after the reset it's stored
// for, so the compiler drops a plain store as dead (it did, and the firmware
// reset forever)
static volatile uint32_t cleanStartMagic __attribute__((section(".noinit")));

// .init3 runs after the stack is set up and before .data and .bss are
// initialised, so only the magics (.noinit) may be touched
void bootloaderJump() __attribute__((naked, used, section(".init3")));
void bootloaderJump() {
	if (bootloaderMagic == BOOTLOADER_MAGIC) {
		bootloaderMagic = 0;
		jumpToBootloader();
	}
	if (cleanStartMagic != CLEAN_START_MAGIC) {
		cleanStartMagic = CLEAN_START_MAGIC;
		wdt_enable(WDTO_15MS);
		while (1) {}
	}
	cleanStartMagic = 0;
}

// End of the image (.text, then .data's initial values) as the linker lays
// it out; avr-objcopy -O binary writes exactly [0, here)
extern const char __data_load_end;

uint32_t imageLength;
uint32_t imageCRC;

void imageInfoInit() {
	imageLength = pgm_get_far_address(__data_load_end);
	uint32_t crc = 0xFFFFFFFFUL;
	for (uint32_t addr = 0; addr < imageLength; addr++) {
		crc ^= pgm_read_byte_far(addr);
		for (uint8_t bit = 0; bit < 8; bit++) {
			crc = (crc >> 1) ^ (0xEDB88320UL & -(crc & 1));
		}
	}
	imageCRC = ~crc;
}
