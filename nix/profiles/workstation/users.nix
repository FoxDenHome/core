{
  config,
  lib,
  pkgs,
  ...
}:
let
  # Same IDs Kanidm gives doridian on the servers, so files keep their owner
  # across machines (NFS, rsync, restored homes)
  doridianId = 2006;
in
{
  # Users are local; Kanidm only supplies their SSH keys
  foxDen.services.kanidm = {
    login = false;
    sshKeysOnly = true;
  };

  users.groups = {
    doridian.gid = doridianId;
    # Arch's realtime-privileges
    realtime = { };
  };

  users.users.doridian = {
    uid = doridianId;
    group = "doridian";
    isNormalUser = true;
    description = "Doridian";
    shell = pkgs.fish;
    extraGroups = [
      "wheel"
      "share"
      "audio"
      "video"
      "render"
      "input"
      "dialout"
      "lp"
      "scanner"
      "tss"
      "kvm"
      "librepods"
      "libvirtd"
      "networkmanager"
      "podman"
      "realtime"
      "wireshark"
    ];
    hashedPasswordFile =
      lib.mkIf config.foxDen.sops.available
        config.sops.secrets."doridian-password-hash".path;
  };

  # root-password-hash comes from modules/nixos/sops.nix
  sops.secrets."doridian-password-hash" = config.lib.foxDen.sops.mkIfAvailable {
    neededForUsers = true;
  };

  # No sudo (base.nix disables it and aliases sudo to run0); run0 asks polkit.
  # These units wheel may start/stop without a prompt (10-wheel-services.rules on Arch).
  security.polkit.extraConfig = ''
    const WHEEL_SERVICES = {
      "fw-fanctrl.service": true,
      "lactd.service": true,
      "openlinkhub.service": true,
    };
    polkit.addRule(function(action, subject) {
      if (action.id === "org.freedesktop.systemd1.manage-units" &&
        WHEEL_SERVICES[action.lookup("unit")] &&
        subject.isInGroup("wheel"))
        {
          return polkit.Result.YES;
        }
    });
  '';

  security.pam.loginLimits = [
    {
      domain = "@realtime";
      type = "-";
      item = "rtprio";
      value = "98";
    }
    {
      domain = "@realtime";
      type = "-";
      item = "nice";
      value = "-11";
    }
  ];
}
