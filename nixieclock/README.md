# nixieclock

Firmware for the nixie clock's ATmega2560 (formerly
[FoxDenHome/NixieClockDori](https://github.com/FoxDenHome/NixieClockDori)).
The clock is driven by a Mega2560+WiFi R3 board: an ATmega2560, which the
clock needs for its 5 V GPIO, and an ESP8266 on the same board, which runs
ESPHome (`homeassistant/esphome/custom-clock-nixie-dori.yaml`) and talks to
the ATmega over a UART (the `^` commands in `src/serial.cpp`).

The clock has no controls of its own: the ESP8266 is its only input. There is
no RTC either, and no buttons are read.

## Updates

The ATmega is never flashed from a PC. nix builds this firmware
(`nix/packages/nixieclock`), and islandfox puts the `.hex` into the ESPHome
config dir (`firmware/nixieclock.hex`, `homeassistant.nix`). Compiling the
clock in the ESPHome dashboard builds it into the ESP8266's firmware. Once the
ESP8266 runs that, its `stk500v2` update entity
(`homeassistant/esphome/components/stk500v2`) does the rest:

1. About 10 s after boot it sends `^V`. The firmware answers with its image's
   length and CRC-32 (`^$VOK 31650 f90f1323`), computed over its own flash at
   startup.
   No answer counts as unknown, not out of date: nothing gets flashed, and it
   asks again every 30 s. Each unanswered `^V` is followed by the bootloader's
   leave message: at power-on the bootloader hears the ESP8266's boot output
   and then waits until the line has been quiet for ~9 s, which the ESP8266's
   queries and writes would keep it from ever being. The firmware ignores
   the frame.
2. If that isn't the image the ESP8266 carries, it sends `^B`. The firmware
   then resets into the Mega's stk500v2 bootloader: it sets a magic word in
   `.noinit` RAM and lets the watchdog reset the chip. The bootloader hands a
   watchdog reset straight back to the application, whose `.init3` sees the
   magic and jumps into the bootloader. See `src/reset.cpp`.
3. The ESP8266 flashes the image page by page over STK500v2, the same
   protocol avrdude speaks to the bootloader. It reads every page back to
   verify it, then leaves the bootloader, which starts the new firmware.
   EEPROM (the clock's settings) is left alone.

HA shows all of this as the clock's "Clock firmware" update entity, with
progress. Installing it there also starts a flash.

If the ATmega can't be talked into its bootloader, because its firmware is
older than `^B` or a flash broke off halfway, it needs USB once more (see
Building). The update entity's summary says so after a failed flash.
Catching the bootloader's wait after a power-on from the ESP8266 didn't work
(the first flash on the clock was tried that way), so it isn't attempted.

A wire from an ESP8266 GPIO to the ATmega's RESET makes this independent of
the firmware: give the update entity `reset_pin`. Put a diode in that wire,
cathode toward the ESP8266. RESET is pulled up to 5 V, and the ESP8266's pins
are 3.3 V.

## Commands

All come from the ESP8266 (HA's actions on the clock, or its `command` action
for any of them):

- `^T`: the time of day, from HA, which the clock then keeps on its own
  oscillator (it shows no date)
- `^S`: the outdoor temperature
- `^F`: a message shown for a while (the air quality alerts)
- `^C`, `^W`: countdown and stopwatch
- `^?`: the screen shown otherwise (time or temperature)
- `^E`: the effect when digits change
- `^P`: anti-poisoning (it also runs by itself every 10 minutes and at night)
- `^V`, `^B`: firmware version and bootloader (see Updates)

The underlight stays off except under a message, countdown or stopwatch, in
the color their command carries. The EEPROM holds only the effect.

## Time and temperature

The clock keeps neither the time from HA nor the outdoor temperature across a
restart, and shows neither until the ESP8266 sent them. At the end of
`setup()` the firmware sends `^$R` to the ESP8266, whose update component then
asks `^V` and, once answered, runs `on_ready` (also after a flash, the
ESP8266's own boot, and a time without answers). It sends both again.

## Startup

Every start of the firmware goes through one watchdog reset of its own
(`.init3` in `src/reset.cpp`). After a power-on the bootloader runs first, and
on UART0 it hears whatever the ESP8266 prints while it boots. The state it
handed over then kept SPI from reaching the tubes: they stayed in their
power-on pattern (the underlight worked) until the next restart. The
bootloader clears MCUSR, so the firmware can't tell a power-on from any other
start: a magic word in `.noinit` RAM marks the second start instead, after
which the reset has put every register back to its default.

## Board setup

- DIP switches 1 and 2 ON, 3 to 8 OFF: ATmega and ESP8266 connected, USB to
  neither.
- Slide switch on RXD0/TXD0: the ESP8266 is on the ATmega's UART0, which is
  where the bootloader listens. Older firmware expected RXD3/TXD3, but it
  answers commands on UART0, too.

The firmware talks to the ESP8266 on `Serial` (UART0).

## Building

```sh
nix build ./nix#nixieclock       # result/nixieclock.{hex,bin,elf}
```

PlatformIO works too, for flashing over USB with the board's DIP switches 3
and 4 ON: `uvx --from platformio pio run -t upload` (from here). Turn them off
again afterwards, or USB and the ESP8266 share UART0. Its image differs from
nix's, so the ESP8266 replaces it with nix's over `^B` at its next check.
