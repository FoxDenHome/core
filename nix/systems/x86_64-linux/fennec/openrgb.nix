{ pkgs, ... }:
{
  # The OpenRGB service keeps its state in /var/lib/OpenRGB; this pins the parts of it
  # we care about on every start, so GUI edits to them last only until the next restart.
  # - openrgb/Configuration.json holds the zone sizes (the mainboard's ARGB headers can't
  #   be detected, so their LED counts live only here). Profiles don't carry sizes.
  # - openrgb/Default.json is the colour profile. OpenRGB starts and resumes with
  #   Brightness, the copy of it that rgb-brightness scales to the global brightness
  #   (rgb-brightness.nix); until that has written one, Brightness is Default.
  # - OpenLinkHub owns the Corsair gear: keep OpenRGB's Corsair detectors off so the two
  #   don't fight over the hub. The DRAM (SMBus) stays with OpenRGB while OpenLinkHub's
  #   memory support is off. Existing Corsair keys are matched, since OpenRGB adds every
  #   detector to OpenRGB.json on its first run; the hub is named so that run skips it too.
  # Wait for the mainboard's Aura controller (/dev/rgb/aura) and the Lian Li SL wireless
  # dongle's two halves (/dev/rgb/sl-tx, /dev/rgb/sl-rx; udev rules in devices.nix): OpenRGB only
  # detects devices at startup.
  systemd.services.openrgb.wants = [
    "dev-rgb-aura.device"
    "dev-rgb-sl\\x2dtx.device"
    "dev-rgb-sl\\x2drx.device"
  ];
  systemd.services.openrgb.after = [
    "dev-rgb-aura.device"
    "dev-rgb-sl\\x2dtx.device"
    "dev-rgb-sl\\x2drx.device"
  ];

  # The Strimer Wireless cables hang off a Lian Li SL wireless dongle (0416:8040/8041), which
  # OpenRGB 1.1 doesn't know. The patch adds it (after FoxDen/llcontrol): one controller per
  # RF device bound to the dongle. Their LED effects are compressed with tinyuz, whose
  # encoder (and the bits of HDiffPatch it uses) the build drops into dependencies/.
  services.hardware.openrgb.package = pkgs.openrgb.overrideAttrs (old: {
    patches = (old.patches or [ ]) ++ [ ./openrgb/lianli-sl-wireless.patch ];
    postPatch = (old.postPatch or "") + ''
      cp -r --no-preserve=mode ${
        pkgs.fetchFromGitHub {
          owner = "sisong";
          repo = "tinyuz";
          rev = "d66d58edd2d67c23c899ff3017466472dcd50c3b";
          hash = "sha256-39PRbZpIc5kUKaVqB4e8dIIs1Az6Svz6xQlkQIt3cco=";
        }
      } dependencies/tinyuz
      cp -r --no-preserve=mode ${
        pkgs.fetchFromGitHub {
          owner = "sisong";
          repo = "HDiffPatch";
          rev = "53034d0dff98726b4656d565e2ed2cf96d69a87c";
          hash = "sha256-x2QyUL0BR/c+NfefDoG3dnzXrg6ef0Z7t/qvGD8G/OU=";
        }
      } dependencies/HDiffPatch
    '';
  });
  systemd.services.openrgb.serviceConfig.ExecStartPre = pkgs.writeShellScript "openrgb-config" ''
    set -euo pipefail
    dir=/var/lib/OpenRGB
    install -D -m 644 ${./openrgb/Configuration.json} "$dir/Configuration.json"
    install -D -m 644 ${./openrgb/Default.json} "$dir/profiles/Default.json"
    [ -e "$dir/profiles/Brightness.json" ] || install -m 644 ${./openrgb/Default.json} "$dir/profiles/Brightness.json"

    cfg="$dir/OpenRGB.json"
    [ -s "$cfg" ] || echo '{}' > "$cfg"
    ${pkgs.jq}/bin/jq '
      .Detectors.detectors |= (
        (. // {}) + {"Corsair iCUE Link System Hub": false}
        | with_entries(
            if (.key | test("^Corsair")) and (.key | test("DRAM|Vengeance") | not)
            then .value = false else . end)
      )
      | .ProfileManager.service_startup_profile = {"enabled": true, "name": "Brightness"}
      | .ProfileManager.resume_profile = {"enabled": true, "name": "Brightness"}
      ' "$cfg" > "$cfg.tmp"
    mv "$cfg.tmp" "$cfg"
  '';
}
