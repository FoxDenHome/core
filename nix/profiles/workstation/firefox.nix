# Firefox's extensions, installed by policy (normal_installed: each can still be
# disabled or removed per profile, and AMO keeps them updated), and the native
# messaging hosts some of them need.
#
# Web Bluetooth, WebHID and WebUSB, which Firefox has none of, are each an
# extension plus a native messaging host it spawns as the user:
#   WebBT      Web Bluetooth over BlueZ (webbt-server)
#   WebHID     WebHID over hidraw (webhid). Turn on "Daemon as NM host" in its
#              options: without it the extension wants a system daemon. Its udev
#              rules give the seat's user hidraw (uaccess), security keys excluded.
#   awawausb   WebUSB over usbfs (awawausb). Not on AMO, so from its release (it
#              doesn't update itself). A device needs a uaccess rule (udev.nix).
{ lib, pkgs, ... }:
let
  amo = slug: "https://addons.mozilla.org/firefox/downloads/latest/${slug}/latest.xpi";
  fromAmo = builtins.mapAttrs (
    _: slug: {
      installation_mode = "normal_installed";
      install_url = amo slug;
    }
  );
  awawausbVersion = pkgs.awawausb.version;
  autofillVersion = (lib.importJSON ../../../oauth-jit-radius/autofill/package.json).version;
in
{
  programs.firefox = {
    nativeMessagingHosts.packages = with pkgs; [
      awawausb
      webbt-server
      webhid
    ];
    policies.ExtensionSettings =
      fromAmo {
        "uBlock0@raymondhill.net" = "ublock-origin";
        "keepassxc-browser@keepassxc.org" = "keepassxc-browser";
        "plasma-browser-integration@kde.org" = "plasma-integration";
        "sponsorBlocker@ajay.app" = "sponsorblock";
        "{762f9885-5a13-4abd-9c77-433dcd38b8fd}" = "return-youtube-dislikes";
        "{9a3104a2-02c2-464c-b069-82344e5ed4ec}" = "youtube-no-translation";
        "{76ef94a4-e3d0-4c6f-961a-d38a429a332b}" = "ttv-lol-pro";
        "amptra@keepa.com" = "keepa";
        "webbt@ff" = "webbt";
        "webhid@k4zoku.dev" = "webhid";
      }
      // {
        # oauth-jit-radius/autofill, signed on AMO (unlisted) and published to the
        # package registry by radius-autofill.yml; it updates itself from there
        "foxden-radius-autofill@foxden.network" = {
          installation_mode = "normal_installed";
          install_url = "https://git.foxden.network/api/packages/FoxDen/generic/foxden-radius-autofill/${autofillVersion}/foxden-radius-autofill-${autofillVersion}.xpi";
        };
        "awawausb@arcanenibble.com" = {
          installation_mode = "normal_installed";
          install_url = "https://github.com/ArcaneNibble/awawausb/releases/download/v${awawausbVersion}/awawausb-signed-${awawausbVersion}.xpi";
        };
      };
  };

  services.udev.packages = [ pkgs.webhid ];
}
