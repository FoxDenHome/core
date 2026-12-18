# Apple devices: iPhone sideloading (iloader), AirPods (LibrePods), AirPlay (foxCast)
# foxCast's tray app starts with Plasma (its XDG autostart entry).
{ pkgs, ... }:
{
  # iloader talks to the phone through usbmuxd
  services.usbmuxd.enable = true;

  # AirPods only unlock some features (hearing aid, transparency tuning) for a
  # device whose DID profile carries Apple's vendor ID (0x004C)
  hardware.bluetooth.settings.General.DeviceID = "bluetooth:004C:0000:0000";

  # Installs a cap_net_admin wrapper for the librepods group (see users.nix)
  programs.librepods.enable = true;

  environment.systemPackages = with pkgs; [
    foxcast
    iloader
    libimobiledevice
  ];

  # usbmuxd's pairing records, so the phone doesn't ask "Trust this computer?" after every boot
  environment.persistence."/nix/persist/system".directories = [ "/var/lib/lockdown" ];
}
