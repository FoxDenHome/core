{ pkgs, ... }:
let
  ip = "${pkgs.iproute2}/bin/ip";
  sysctl = "${pkgs.procps}/bin/sysctl";
  ethtool = "${pkgs.ethtool}/bin/ethtool";
in
{
  # mlx5.nix already sets rx_cqe_compress, rxhash and the ring sizes on every mlx5 port
  services.udev.extraRules = ''
    ACTION=="add", SUBSYSTEM=="net", ENV{ID_NET_DRIVER}=="mlx5_core", TEST!="device/physfn", \
      RUN+="${ethtool} -K $name tls-hw-tx-offload on tls-hw-rx-offload on"

    # BlueField DPU: rshim's tmfifo console network, and the NFS export it boots from
    ACTION=="add", SUBSYSTEM=="net", KERNEL=="tmfifo_net0", \
      RUN+="${ip} addr replace 192.168.100.1/30 dev tmfifo_net0", \
      RUN+="${sysctl} -qw net.ipv6.conf.tmfifo_net0.disable_ipv6=1", \
      RUN+="${ip} link set tmfifo_net0 up"
  '';

  networking.networkmanager.unmanaged = [ "interface-name:tmfifo_net0" ];

  # MT7927 Bluetooth (13d3:3588). Without its firmware the chip hangs and stalls
  # reboots, so it was off in the BIOS until this was in place.
  hardware.firmware = [ pkgs.mt7927-bt-firmware ];

  services.nfs.server = {
    enable = true;
    exports = ''
      /mnt/bluefield 192.168.101.2(rw,async,no_subtree_check,no_root_squash)
    '';
  };
  networking.firewall.extraInputRules = ''
    ip saddr 192.168.101.2 tcp dport 2049 accept
  '';

  # Corsair iCUE LINK hub; the web UI is on 127.0.0.1:27003
  services.udev.packages = [ pkgs.openlinkhub ];
  users.users.openlinkhub = {
    isSystemUser = true;
    group = "openlinkhub";
  };
  users.groups.openlinkhub = { };
  systemd.services.openlinkhub = {
    description = "Open source interface for iCUE LINK System Hub, Corsair AIOs and Hubs";
    wantedBy = [ "multi-user.target" ];
    serviceConfig = {
      User = "openlinkhub";
      Group = "openlinkhub";
      StateDirectory = "openlinkhub";
      WorkingDirectory = "/var/lib/openlinkhub";
      # Assets follow the package; the database holds the user's profiles, so only add to it
      ExecStartPre = pkgs.writeShellScript "openlinkhub-assets" ''
        src=${pkgs.openlinkhub}/opt/OpenLinkHub
        ${pkgs.coreutils}/bin/rm -rf static web
        ${pkgs.coreutils}/bin/cp -r --no-preserve=mode "$src/static" "$src/web" .
        ${pkgs.coreutils}/bin/cp -rn --no-preserve=mode "$src/database" .
      '';
      ExecStart = "${pkgs.openlinkhub}/bin/OpenLinkHub";
      Restart = "on-failure";
      RestartSec = 5;
    };
  };
  # OpenLinkHub owns the Corsair gear: keep OpenRGB's Corsair detectors off so the two
  # don't fight over the hub. The DRAM (SMBus) stays with OpenRGB while OpenLinkHub's
  # memory support is off. Existing Corsair keys are matched, since OpenRGB adds every
  # detector to OpenRGB.json on its first run; the hub is named so that run skips it too.
  systemd.services.openrgb.serviceConfig.ExecStartPre = pkgs.writeShellScript "openrgb-no-corsair" ''
    set -euo pipefail
    cfg=/var/lib/OpenRGB/OpenRGB.json
    [ -s "$cfg" ] || echo '{}' > "$cfg"
    ${pkgs.jq}/bin/jq '
      .Detectors.detectors |= (
        (. // {}) + {"Corsair iCUE Link System Hub": false}
        | with_entries(
            if (.key | test("^Corsair")) and (.key | test("DRAM|Vengeance") | not)
            then .value = false else . end)
      )' "$cfg" > "$cfg.tmp"
    mv "$cfg.tmp" "$cfg"
  '';

  environment.persistence."/nix/persist/system".directories = [
    "/mnt/bluefield"
    "/var/lib/nfs"
    {
      directory = "/var/lib/openlinkhub";
      user = "openlinkhub";
      group = "openlinkhub";
    }
  ];
}
