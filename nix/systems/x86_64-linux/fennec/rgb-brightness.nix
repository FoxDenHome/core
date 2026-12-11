{ pkgs, ... }:
let
  rgb-brightness = pkgs.writers.writePython3Bin "rgb-brightness" {
    flakeIgnore = [ "E501" ];
  } (builtins.readFile ./rgb-brightness.py);
in
{
  # One brightness for OpenRGB and OpenLinkHub, which Plasma shows as the keyboard
  # backlight (slider in the brightness applet, keyboard brightness keys): see
  # rgb-brightness.py. OpenRGB starts and resumes with the dimmed profile it writes
  # (openrgb.nix), so only OpenLinkHub needs it set again after a restart.
  # The level is a gain on the calibrated colours: openrgb/Default.json for OpenRGB, and
  # for the iCUE LINK hub a peak of 20 (it was 10,0,20; its pinned static colour is the
  # full-intensity 128,0,255, which its brightness slider scales).
  systemd.services.rgb-brightness = {
    description = "RGB brightness as a keyboard backlight (OpenRGB, OpenLinkHub)";
    wantedBy = [ "multi-user.target" ];
    # The LED should be there before UPower and Plasma look (UPower also takes it later)
    before = [
      "upower.service"
      "display-manager.service"
    ];
    after = [ "systemd-modules-load.service" ];
    serviceConfig = {
      Type = "notify";
      NotifyAccess = "main";
      ExecStart = "${rgb-brightness}/bin/rgb-brightness --state /var/lib/rgb-brightness/level --openrgb-base ${./openrgb/Default.json} --openrgb-profiles /var/lib/OpenRGB/profiles --openrgb-profile Brightness --openlinkhub-device CA3F3A00D3F6BD54B64ECC515474F0CB=20";
      StateDirectory = "rgb-brightness";
      Restart = "always";
      RestartSec = 5;
    };
  };
  environment.persistence."/nix/persist/system".directories = [ "/var/lib/rgb-brightness" ];
}
