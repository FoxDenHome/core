# doridian's Plasma panel: one bottom panel on every screen, with these widgets in
# this order. files/kde/panels.ts makes the running shell match at login (and when
# this changes); `foxden-plasma-panels` does it by hand, e.g. after plugging in a
# screen. A screen's panel is only rebuilt when its widgets differ, and pinned
# launchers carry over, so they stay unmanaged. Widget settings not listed here
# (and everything on the desktop) stay unmanaged too.
{ pkgs, foxDenLib, ... }:
let
  layout = {
    location = "bottom";
    height = 44;
    hiding = "none";
    floating = false;
    alignment = "center";
    lengthMode = "fill";

    # config: { "<group>[/<subgroup>]" = { key = value; }; }, as in the
    # widget's config dialog (its main.xml)
    widgets = [
      {
        plugin = "org.kde.plasma.kickoff";
        globalShortcut = "Alt+F1";
        config.General.icon = "applications-all";
      }
      { plugin = "org.kde.plasma.pager"; }
      {
        plugin = "org.kde.plasma.icontasks";
        config.General.showOnlyCurrentScreen = true;
      }
      { plugin = "org.kde.plasma.marginsseparator"; }
      {
        plugin = "org.kde.plasma.systemtray";
        config.General = {
          # Always in the panel; the rest of extraItems sits in the popup
          shownItems = [
            "org.kde.plasma.bluetooth"
            "org.kde.plasma.volume"
            "org.kde.plasma.brightness"
            "org.kde.plasma.battery"
          ];
          # Enabled tray items (merkuro's contact applet is off)
          extraItems = [
            "org.kde.kdeconnect"
            "org.kde.kscreen"
            "org.kde.plasma.battery"
            "org.kde.plasma.bluetooth"
            "org.kde.plasma.brightness"
            "org.kde.plasma.cameraindicator"
            "org.kde.plasma.clipboard"
            "org.kde.plasma.devicenotifier"
            "org.kde.plasma.dwellclicker"
            "org.kde.plasma.keyboardindicator"
            "org.kde.plasma.keyboardlayout"
            "org.kde.plasma.manage-inputmethod"
            "org.kde.plasma.mediacontroller"
            "org.kde.plasma.networkmanagement"
            "org.kde.plasma.notifications"
            "org.kde.plasma.printmanager"
            "org.kde.plasma.volume"
            "org.kde.plasma.weather"
          ];
        };
      }
      # packages/plasma-claude-usage
      { plugin = "org.kde.plasma.claudeusage"; }
      {
        plugin = "org.kde.plasma.digitalclock";
        config.Appearance = {
          autoFontAndSize = false;
          fontFamily = "Noto Sans";
          fontSize = 12;
          fontStyleName = "Regular";
          fontWeight = 400;
          dateFormat = "custom";
          customDateFormat = "dd.MM.yyyy";
          selectedTimeZones = [
            "Local"
            "Europe/Berlin"
          ];
          # Qt.Checked: always, regardless of locale
          showSeconds = 2;
          use24hFormat = 2;
        };
      }
    ];
  };

  # Plasma's JS engine (QJSEngine) only promises ES2016
  panelsJs = foxDenLib.typescript.mkScript {
    inherit pkgs;
    name = "panels.js";
    root = ../../files;
    files = [
      ../../files/kde/panels.ts
      ../../files/kde/plasma.d.ts
      ../../files/kde/tsconfig.json
      ../../files/typescript/tsconfig.base.json
    ];
    project = "kde";
    entry = "kde/panels.ts";
    target = "es2016";
  };

  script = pkgs.runCommand "foxden-plasma-panels.js" { } ''
    cat ${pkgs.writeText "layout.js" "const layout = ${builtins.toJSON layout};\n"} ${panelsJs} > $out
  '';

  apply = pkgs.writeShellApplication {
    name = "foxden-plasma-panels";
    runtimeInputs = [ pkgs.kdePackages.qttools ];
    text = ''
      # plasmashell owns its bus name before it has loaded its containments; the
      # script says not-ready until then
      for _ in $(seq 60); do
        if out="$(qdbus org.kde.plasmashell /PlasmaShell org.kde.PlasmaShell.evaluateScript "$(cat ${script})" 2>&1)"; then
          case "$out" in
            *not-ready*) ;;
            *ok) printf '%s\n' "''${out%ok}"; exit 0 ;;
            *) printf '%s\n' "$out" >&2; exit 1 ;;
          esac
        fi
        sleep 1
      done
      echo "plasmashell not ready: $out" >&2
      exit 1
    '';
  };
in
{
  environment.systemPackages = [ pkgs.plasma-claude-usage ];

  home-manager.users.doridian = {
    home.packages = [ apply ];

    systemd.user.services.foxden-plasma-panels = {
      Unit = {
        Description = "Apply the FoxDen Plasma panel layout";
        After = [ "plasma-plasmashell.service" ];
        PartOf = [ "graphical-session.target" ];
        # Rerun by home-manager's activation when the script changes
        X-Restart-Triggers = [ "${script}" ];
      };
      Service = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${apply}/bin/foxden-plasma-panels";
      };
      Install.WantedBy = [ "plasma-workspace.target" ];
    };
  };
}
