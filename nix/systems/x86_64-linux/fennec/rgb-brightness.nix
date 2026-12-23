{
  lib,
  pkgs,
  utils,
  ...
}:
let
  rgb-brightness = pkgs.writers.writePython3Bin "rgb-brightness" {
    # As ruff format has it
    flakeIgnore = [
      "E203"
      "E501"
      "W503"
    ];
  } (builtins.readFile ./rgb-brightness.py);
in
{
  # One brightness for OpenRGB and OpenLinkHub, which Plasma shows as the keyboard
  # backlight (slider in the brightness applet, keyboard brightness keys): see
  # rgb-brightness.py. OpenRGB starts and resumes with the dimmed profile it writes
  # (openrgb.nix), so only OpenLinkHub needs it set again after a restart.
  # The level is a gain on the calibrated colours: openrgb/Default.json for OpenRGB, and
  # for the iCUE LINK hub a peak of 20 (it was 10,0,20; its pinned effect has the
  # full-intensity 128,0,255, which its brightness slider scales).
  # It also makes OpenRGB's effects follow the CPU and GPU: the GPU's LEDs are on ARGB header 2
  # (External Control in the profile), the Strimer Wireless cables feed the GPU and the board.
  systemd.services.rgb-brightness = {
    description = "RGB brightness as a keyboard backlight, and effects (OpenRGB, OpenLinkHub)";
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
      ExecStart = utils.escapeSystemdExecArgs (
        [
          (lib.getExe rgb-brightness)
          "--state=/var/lib/rgb-brightness/level"
          "--openrgb-base=${./openrgb/Default.json}"
          "--openrgb-profiles=/var/lib/OpenRGB/profiles"
          "--openrgb-profile=Brightness"
          "--openlinkhub-device=CA3F3A00D3F6BD54B64ECC515474F0CB=20"
        ]
        ++ lib.mapAttrsToList (zone: heat: "--openrgb-nebula=${zone}=${heat}") {
          "Addressable RGB Header 1" = "system";
          # The GPU's red and green are far stronger than its blue (measured with a webcam:
          # 2,0,166 is the fans' purple, 2,2,166 a soft white)
          "Addressable RGB Header 2" = "gpu:0.024,0.015,1";
          "Addressable RGB Header 3" = "system";
          "Addressable RGB Header 4" = "system";
        }
        ++ lib.mapAttrsToList (cable: heat: "--openrgb-warp-core=${cable}=${heat}") {
          "Lian Li Strimer Wireless 3x8-Pin" = "gpu";
          "Lian Li Strimer Wireless 24-Pin" = "cpu";
        }
      );
      StateDirectory = "rgb-brightness";
      Restart = "always";
      RestartSec = 5;
    };
  };
  environment.persistence."/nix/persist/system".directories = [ "/var/lib/rgb-brightness" ];
}
