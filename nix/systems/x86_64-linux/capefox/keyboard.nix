# Keyboard backlight and brightness-key helpers for the Framework 16, carried over
# from the Arch install
{ pkgs, ... }:
let
  doubletapPython = pkgs.python3.withPackages (ps: [ ps.pygobject3 ]);
in
{
  # viauled registers the RGB keyboard's backlight through /dev/uleds
  boot.kernelModules = [ "uleds" ];

  systemd.services.viauled = {
    description = "VIA uled";
    before = [ "upower.service" ];
    after = [
      "local-fs.target"
      "systemd-modules-load.service"
    ];
    wantedBy = [ "multi-user.target" ];
    startLimitIntervalSec = 0;
    serviceConfig = {
      ExecStart = "${pkgs.viauled}/bin/viauled";
      # Hold startup confirmation until the LED exists, so upower sees it
      ExecStartPost = "${pkgs.viauled}/bin/viauled -w";
      Restart = "always";
      RestartSec = 30;
    };
  };

  home-manager.users.doridian.systemd.user.services = {
    # Fade the keyboard backlight out after 10s idle (writes the LED as dialout)
    kbidle = {
      Unit = {
        Description = "KBIdle";
        PartOf = [ "graphical-session.target" ];
        After = [ "graphical-session.target" ];
      };
      Service = {
        ExecStart = "${pkgs.kbidle}/bin/kbidle 10000";
        Restart = "always";
        RestartSec = 5;
      };
      Install.WantedBy = [ "graphical-session.target" ];
    };

    brightness-doubletap-off = {
      Unit = {
        Description = "Turn screen off on double-tap of brightness-down at minimum";
        PartOf = [ "graphical-session.target" ];
        After = [ "graphical-session.target" ];
      };
      Service = {
        ExecStart = "${doubletapPython}/bin/python3 ${./brightness-doubletap-off.py}";
        Environment = [ "GI_TYPELIB_PATH=${pkgs.glib.out}/lib/girepository-1.0" ];
        Restart = "on-failure";
      };
      Install.WantedBy = [ "graphical-session.target" ];
    };
  };
}
