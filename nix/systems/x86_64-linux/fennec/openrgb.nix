{ pkgs, ... }:
{
  # The OpenRGB service keeps its state in /var/lib/OpenRGB; this pins the parts of it
  # we care about on every start, so GUI edits to them last only until the next restart.
  # - openrgb/Configuration.json holds the zone sizes (the mainboard's ARGB headers can't
  #   be detected, so their LED counts live only here). Profiles don't carry sizes.
  # - openrgb/Default.json is the colour profile, loaded on service startup and resume.
  # - OpenLinkHub owns the Corsair gear: keep OpenRGB's Corsair detectors off so the two
  #   don't fight over the hub. The DRAM (SMBus) stays with OpenRGB while OpenLinkHub's
  #   memory support is off. Existing Corsair keys are matched, since OpenRGB adds every
  #   detector to OpenRGB.json on its first run; the hub is named so that run skips it too.
  # Wait for the mainboard's Aura controller (/dev/rgb/aura, udev rule in devices.nix): OpenRGB only
  # detects HID devices at startup.
  systemd.services.openrgb.wants = [ "dev-rgb-aura.device" ];
  systemd.services.openrgb.after = [ "dev-rgb-aura.device" ];
  systemd.services.openrgb.serviceConfig.ExecStartPre = pkgs.writeShellScript "openrgb-config" ''
    set -euo pipefail
    dir=/var/lib/OpenRGB
    install -D -m 644 ${./openrgb/Configuration.json} "$dir/Configuration.json"
    install -D -m 644 ${./openrgb/Default.json} "$dir/profiles/Default.json"

    cfg="$dir/OpenRGB.json"
    [ -s "$cfg" ] || echo '{}' > "$cfg"
    ${pkgs.jq}/bin/jq '
      .Detectors.detectors |= (
        (. // {}) + {"Corsair iCUE Link System Hub": false}
        | with_entries(
            if (.key | test("^Corsair")) and (.key | test("DRAM|Vengeance") | not)
            then .value = false else . end)
      )
      | .ProfileManager.service_startup_profile = {"enabled": true, "name": "Default"}
      | .ProfileManager.resume_profile = {"enabled": true, "name": "Default"}
      ' "$cfg" > "$cfg.tmp"
    mv "$cfg.tmp" "$cfg"
  '';
}
