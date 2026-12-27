{ pkgs, ... }:
let
  ip = "${pkgs.iproute2}/bin/ip";
  sysctl = "${pkgs.procps}/bin/sysctl";
  ethtool = "${pkgs.ethtool}/bin/ethtool";

  # The patch adds the effect Temperature Nebula, as OpenLinkHub's own are either animated or
  # follow a temperature, never both. In it each QX fan follows its own sensor and the pump
  # the CPU, between the MinTemps and MaxTemps of the hub's profile.
  openlinkhub = pkgs.openlinkhub.overrideAttrs (old: {
    patches = (old.patches or [ ]) ++ [ ./openlinkhub-temperature-nebula.patch ];
  });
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

    # OpenLinkHub and OpenRGB scan for HID devices once, at startup. Symlink the hidraw
    # nodes they need, which (with TAG systemd) gives device units both can wait for: a USB
    # port stuck in reset retries (e.g. behind the USB switch) holds up usbhid binding for
    # every device on the box, and a service that starts early then comes up without its hardware.
    # Match on the ID_* properties usb_id imports: all ATTRS{} keys of a rule have to match on
    # one parent, and bInterfaceNumber sits on the interface while idVendor sits on the device.
    SUBSYSTEM=="hidraw", ENV{ID_USB_VENDOR_ID}=="1b1c", ENV{ID_USB_MODEL_ID}=="0c3f", \
      ENV{ID_USB_INTERFACE_NUM}=="00", TAG+="systemd", SYMLINK+="rgb/icuelink"
    SUBSYSTEM=="hidraw", ENV{ID_USB_VENDOR_ID}=="0b05", ENV{ID_USB_MODEL_ID}=="1aa6", \
      TAG+="systemd", SYMLINK+="rgb/aura"
    # Lian Li SL wireless dongle (Strimer Wireless cables): vendor bulk devices, so the USB nodes
    SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ATTR{idVendor}=="0416", ATTR{idProduct}=="8040", \
      TAG+="systemd", SYMLINK+="rgb/sl-tx"
    SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ATTR{idVendor}=="0416", ATTR{idProduct}=="8041", \
      TAG+="systemd", SYMLINK+="rgb/sl-rx"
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
  # Its fans and pump belong to pidfan (pidfan.nix), so "manual" is on in its config: it runs no
  # speed profiles (nor its own coolant protection) and takes duties over its API.
  services.udev.packages = [ openlinkhub ];
  users.users.openlinkhub = {
    isSystemUser = true;
    group = "openlinkhub";
  };
  users.groups.openlinkhub = { };
  systemd.services.openlinkhub = {
    description = "Open source interface for iCUE LINK System Hub, Corsair AIOs and Hubs";
    wantedBy = [ "multi-user.target" ];
    wants = [ "dev-rgb-icuelink.device" ];
    after = [ "dev-rgb-icuelink.device" ];
    serviceConfig = {
      User = "openlinkhub";
      Group = "openlinkhub";
      StateDirectory = "openlinkhub";
      WorkingDirectory = "/var/lib/openlinkhub";
      # Assets follow the package, and its database only fills in what's missing. Our
      # settings (./openlinkhub: config, dashboard, device profiles, RGB, LED and
      # unused fan curves) then go over it on every start, so web UI changes to them last only until
      # the next restart.
      ExecStartPre = pkgs.writeShellScript "openlinkhub-assets" ''
        src=${openlinkhub}/opt/OpenLinkHub
        ${pkgs.coreutils}/bin/rm -rf static web
        ${pkgs.coreutils}/bin/cp -r --no-preserve=mode "$src/static" "$src/web" .
        ${pkgs.coreutils}/bin/cp -rn --no-preserve=mode "$src/database" .
        ${pkgs.coreutils}/bin/cp -r --no-preserve=mode ${./openlinkhub}/. .
      '';
      ExecStart = "${openlinkhub}/bin/OpenLinkHub";
      Restart = "on-failure";
      RestartSec = 5;
    };
  };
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
