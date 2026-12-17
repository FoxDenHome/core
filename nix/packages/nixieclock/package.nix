# The nixie clock's ATmega2560 firmware (nixieclock/), built like PlatformIO's
# megaatmega2560 environment does with the Arduino core, without PlatformIO.
# The ESPHome node beside it (homeassistant/esphome/custom-clock-nixie-dori.yaml)
# carries $out/nixieclock.hex and flashes it over the bootloader.
{ lib, pkgs, ... }:
let
  avr = pkgs.pkgsCross.avr.buildPackages;

  # PlatformIO's framework-arduino-avr 5.2.0 is this core
  core = pkgs.fetchFromGitHub {
    owner = "arduino";
    repo = "ArduinoCore-avr";
    rev = "1.8.6";
    hash = "sha256-wfqGrdDDGdxMiOc06BfOFzvaF0VpVPz+lmjPTkTfvdw=";
  };
  # platformio.ini's lib_deps, at the versions it resolves to
  libs = {
    DS3232RTC = pkgs.fetchFromGitHub {
      owner = "JChristensen";
      repo = "DS3232RTC";
      rev = "2.0.1";
      hash = "sha256-7yIJJtR6D1LPTUkJM/IT0cm6SzpZO7fzGQ8NGmWecU0=";
    };
    OneButton = pkgs.fetchFromGitHub {
      owner = "mathertel";
      repo = "OneButton";
      rev = "2.6.2";
      hash = "sha256-CKU88Om134zPQBNjr4lY7LloVqMbly+j6yVkkcAqZbg=";
    };
    Time = pkgs.fetchFromGitHub {
      owner = "PaulStoffregen";
      repo = "Time";
      rev = "v1.6.1";
      hash = "sha256-YHkiHvPabZ0e4Nt3hYOwNPdKSbRPRmwrGl+d7cxwubs=";
    };
  };
in
pkgs.stdenvNoCC.mkDerivation {
  pname = "nixieclock";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../nixieclock;
    fileset = lib.fileset.unions [
      ../../../nixieclock/include
      ../../../nixieclock/src
    ];
  };

  nativeBuildInputs = [
    avr.gcc
    avr.binutils
  ];

  # Arduino's platform.txt for the Mega 2560
  env = {
    MCU_FLAGS = "-mmcu=atmega2560 -DF_CPU=16000000L -DARDUINO=10819 -DARDUINO_AVR_MEGA2560 -DARDUINO_ARCH_AVR";
    COMMON_FLAGS = "-Os -w -ffunction-sections -fdata-sections -flto";
    # Arduino's avr-gcc is built without __cxa_atexit, nixpkgs' is not, and
    # avr-libc has none (globals are never destroyed anyway)
    CXX_ONLY_FLAGS = "-std=gnu++11 -fpermissive -fno-exceptions -fno-threadsafe-statics -fno-use-cxa-atexit -Wno-error=narrowing";
  };

  buildPhase = ''
    runHook preBuild

    includes=(-Iinclude -I${core}/cores/arduino -I${core}/variants/mega)
    for lib in ${core}/libraries/{EEPROM,SPI,Wire}/src ${libs.DS3232RTC}/src ${libs.OneButton}/src ${libs.Time}; do
      includes+=(-I"$lib")
    done

    compile() { # <source> <object>
      case "$1" in
        *.c) avr-gcc -c -std=gnu11 $MCU_FLAGS $COMMON_FLAGS "''${includes[@]}" "$1" -o "$2" ;;
        *.cpp) avr-g++ -c $CXX_ONLY_FLAGS $MCU_FLAGS $COMMON_FLAGS -DFW_VERSION='"nix"' "''${includes[@]}" "$1" -o "$2" ;;
        *.S) avr-gcc -c -x assembler-with-cpp -flto $MCU_FLAGS "''${includes[@]}" "$1" -o "$2" ;;
      esac
    }

    # The core and the libraries go into an archive, as Arduino does, so only
    # what the firmware uses (and its ISRs) is linked
    mkdir -p obj/core obj/app
    i=0
    for f in ${core}/cores/arduino/*.{c,cpp,S} ${core}/libraries/{SPI,Wire}/src/*.cpp \
        ${core}/libraries/Wire/src/utility/*.c ${libs.DS3232RTC}/src/*.cpp \
        ${libs.OneButton}/src/*.cpp ${libs.Time}/*.cpp; do
      compile "$f" "obj/core/$i-$(basename "$f").o"
      i=$((i + 1))
    done
    avr-gcc-ar rcs core.a obj/core/*.o

    for f in src/*.cpp; do
      compile "$f" "obj/app/$(basename "$f").o"
    done

    avr-gcc $MCU_FLAGS -Os -w -flto -fuse-linker-plugin -Wl,--gc-sections \
      obj/app/*.o core.a -lm -o nixieclock.elf

    # .eeprom isn't written: the clock's settings live there
    avr-objcopy -O ihex -R .eeprom nixieclock.elf nixieclock.hex
    avr-objcopy -O binary -R .eeprom nixieclock.elf nixieclock.bin
    avr-size nixieclock.elf

    # The firmware reports [0, __data_load_end) as its image (^V); the ESP8266
    # compares that with this file, so they have to be the same bytes
    end=$(avr-nm nixieclock.elf | awk '$3 == "__data_load_end" { print $1 }')
    size=$(stat -c %s nixieclock.bin)
    if [ "$((16#$end))" != "$size" ]; then
      echo "image is $size bytes, but __data_load_end is 0x$end" >&2
      exit 1
    fi

    runHook postBuild
  '';

  # Nothing to patch or strip for the host
  dontFixup = true;

  installPhase = ''
    runHook preInstall
    install -Dm444 -t $out nixieclock.elf nixieclock.hex nixieclock.bin
    runHook postInstall
  '';

  meta = {
    description = "Firmware for the nixie clock's ATmega2560";
    license = lib.licenses.mit;
    platforms = lib.platforms.all;
  };
}
