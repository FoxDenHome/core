# Ported from /etc/udev/rules.d on the Arch installs (uucp is dialout here)
{ pkgs, ... }:
let
  chgrp = "${pkgs.coreutils}/bin/chgrp";
  chmod = "${pkgs.coreutils}/bin/chmod";
in
{
  services.udev.packages = with pkgs; [
    minipro
    openterface-qt
    polymath
    qmk-udev-rules
  ];

  # Polymath flashes the Flux keyboard through its RP2040 bootloader, which udisks2
  # has to mount without asking
  environment.etc."polkit-1/rules.d/10-rpi-rp2-mount.rules".source =
    "${pkgs.polymath}/etc/polkit-1/rules.d/10-rpi-rp2-mount.rules";

  services.udev.extraRules = ''
    # TPM for ssh-tpm-agent
    KERNEL=="tpmrm[0-9]*", TAG+="uaccess"

    # Let dialout set backlight and LEDs (keyboard backlight daemons, scripts)
    ACTION=="add", SUBSYSTEM=="backlight", RUN+="${chgrp} dialout /sys/class/backlight/%k/brightness", RUN+="${chmod} g+w /sys/class/backlight/%k/brightness"
    ACTION=="add", SUBSYSTEM=="leds", RUN+="${chgrp} dialout /sys/class/leds/%k/brightness /sys/class/leds/%k/multi_intensity /sys/class/leds/%k/trigger", RUN+="${chmod} g+w /sys/class/leds/%k/brightness /sys/class/leds/%k/multi_intensity /sys/class/leds/%k/trigger"

    # Let dialout read RAPL energy counters (btop's CPU power). Root-only by default
    # because of the PLATYPUS power side channel (CVE-2020-8694)
    ACTION=="add", SUBSYSTEM=="powercap", KERNEL=="intel-rapl:*", RUN+="${chgrp} dialout %S%p/energy_uj", RUN+="${chmod} g+r %S%p/energy_uj"

    # Flipper Zero
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="0483", ATTRS{idProduct}=="5740", ATTRS{manufacturer}=="Flipper Devices Inc.", TAG+="uaccess", GROUP="dialout"
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="0483", ATTRS{idProduct}=="df11", ATTRS{manufacturer}=="STMicroelectronics", TAG+="uaccess", GROUP="dialout"
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="303a", ATTRS{idProduct}=="40??", ATTRS{manufacturer}=="Flipper Devices Inc.", TAG+="uaccess", GROUP="dialout"
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="0483", ATTRS{idProduct}=="5741", ATTRS{manufacturer}=="Flipper Devices Inc.", ENV{ID_SECURITY_TOKEN}="1"

    # Framework (expansion card / input module firmware)
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="32ac", ATTRS{idProduct}=="0012", TAG+="uaccess"
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="32ac", ATTRS{idProduct}=="0014", TAG+="uaccess"

    # Sony NetMD (Web MiniDisc)
    SUBSYSTEM=="usb", ATTR{idVendor}=="054c", ATTR{idProduct}=="00c9", TAG+="uaccess"

    # POWER-Z USB meters
    SUBSYSTEM=="usb", ATTRS{idVendor}=="5fc9", ATTRS{idProduct}=="006[13]", TAG+="uaccess", ENV{ID_MM_DEVICE_IGNORE}="1"
    SUBSYSTEM=="hidraw", ATTRS{idVendor}=="5fc9", ATTRS{idProduct}=="006[13]", TAG+="uaccess"
    SUBSYSTEM=="tty", ATTRS{idVendor}=="5fc9", ATTRS{idProduct}=="006[13]", TAG+="uaccess", ENV{ID_MM_DEVICE_IGNORE}="1"

    # LL-Connect (Lian Li)
    SUBSYSTEMS=="usb|usb_device", ATTRS{idVendor}=="0416", ATTRS{idProduct}=="804[01]", GROUP="dialout", TAG+="uaccess"

    # RadiaCode
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="0483", ATTRS{idProduct}=="f123", TAG+="uaccess", GROUP="dialout"

    # Helios laser DAC
    SUBSYSTEMS=="usb", ATTRS{idVendor}=="1209", ATTRS{idProduct}=="e500", TAG+="uaccess"

    # Logitech G923 (Xbox version) starts in Xbox mode, which has no driver: switch it to
    # HID mode (046d:c26e, hid-logitech-hidpp) with the G920's message. usb-modeswitch-data
    # only knows the G920 (c261).
    ACTION=="add", SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ATTR{idVendor}=="046d", ATTR{idProduct}=="c26d", RUN+="${pkgs.usb-modeswitch}/bin/usb_modeswitch -v 046d -p c26d -m 01 -r 01 -C 03 -M 0f00010142"

    # ODDOR USB handbrake: one axis and no joystick buttons, so udev doesn't take it for a
    # joystick and SDL ignores it
    SUBSYSTEM=="input", KERNEL=="event*", ATTRS{idVendor}=="1021", ATTRS{idProduct}=="1888", ENV{ID_INPUT_JOYSTICK}="1"
  '';
}
