# FoxDen VPN client (vpn/), as `make install-linux` sets it up
{
  lib,
  pkgs,
  config,
  ...
}:
let
  cfg = config.foxDen.vpn;
in
{
  options.foxDen.vpn = {
    shutdownd = lib.mkEnableOption "the daemon's shutdownd feature by default (HomeAssistant may shut this machine down); it can still be switched off in the tray";
  };

  config = {
    # shutdownd listens on 6666 while its feature is on
    networking.firewall.allowedTCPPorts = lib.mkIf cfg.shutdownd [ 6666 ];

    systemd.services.foxden-vpnd = {
      description = "FoxDen VPN";
      wants = [ "network-online.target" ];
      after = [
        "network-online.target"
        "systemd-resolved.service"
      ];
      wantedBy = [ "multi-user.target" ];
      path = with pkgs; [
        cifs-utils
        iproute2
        kmod
        krb5
        systemd
        util-linux
        wireguard-tools
      ];
      serviceConfig = {
        Type = "simple";
        ExecStart = lib.escapeShellArgs (
          [ "${pkgs.foxden-vpn}/bin/foxden-vpnd" ]
          ++ lib.optionals cfg.shutdownd [
            "-features"
            "shutdownd"
          ]
        );
        Restart = "on-failure";
        RestartSec = 5;
        StateDirectory = "foxden-vpn";
        StateDirectoryMode = "0700";
      };
    };

    # The daemon mounts with sec=krb5: the kernel asks request-key for a
    # cifs.spnego key, and cifs.upcall answers it from the user's ccache.
    # NixOS ships no such rule (its request-key.conf comes from the NFS module),
    # so without it every mount fails with "Required key not available".
    environment.etc."request-key.d/cifs.spnego.conf".text = ''
      create cifs.spnego * * ${lib.getExe' pkgs.cifs-utils "cifs.upcall"} %k
    '';

    environment.etc."xdg/autostart/foxden-vpn-tray.desktop".text = ''
      [Desktop Entry]
      Type=Application
      Name=FoxDen VPN
      Comment=FoxDen VPN status and settings
      Exec=${pkgs.foxden-vpn}/bin/foxden-vpnd tray
      Icon=network-vpn
      Categories=Network;
      X-KDE-autostart-phase=2
      NoDisplay=true
    '';

    # The tray's dialogs are Kirigami windows run with Qt's `qml`; kinit for SMB tickets
    environment.systemPackages = with pkgs; [
      foxden-vpn
      kdePackages.qtdeclarative
      kdePackages.kirigami
      kdePackages.kdialog
      krb5
    ];

    environment.persistence."/nix/persist/system".directories = [
      {
        directory = "/var/lib/foxden-vpn";
        mode = "u=rwx,g=,o=";
      }
    ];
  };
}
