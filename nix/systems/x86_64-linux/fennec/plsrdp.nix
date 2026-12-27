# plsrdp (plsrdp/): Plasma sessions from the login screen on, in the browser at
# https://fennec.foxden.network/. With takeover, one desktop moves between the monitors
# and the browser (plsrdp/docs/spikes/S7.md). LAN and VPN only: fennec has no public address and
# nothing forwards to it, and the firewall only lets the FoxDen ranges in.
{ ... }:
let
  port = 3433;
  publicUrl = "https://fennec.foxden.network:${toString port}";
  kanidm = "https://auth.foxden.network";
  clientId = "plsrdp-fennec";
in
{
  services.plsrdp = {
    enable = true;
    inherit port;
    allowedUsers = [ "doridian" ];
    conflictPolicy = "takeover";
    openFirewall = false;
    # Besides the local password. Users are local here, so Kanidm's have to be in
    # allowedUsers to match one.
    oauth = {
      enable = true;
      name = "FoxDen";
      inherit publicUrl clientId;
      issuer = "${kanidm}/oauth2/openid/${clientId}";
      authorizeUrl = "${kanidm}/ui/oauth2";
      tokenUrl = "${kanidm}/oauth2/token";
    };
  };

  # A public client with PKCE; plsrdp takes preferred_username as the local user's name
  foxDen.services.kanidm.oauth2.${clientId} = {
    present = true;
    public = true;
    displayName = "Desktop (fennec)";
    preferShortUsername = true;
    originUrl = "${publicUrl}/oauth/callback";
    originLanding = publicUrl;
    scopeMaps.login-users = [
      "openid"
      "profile"
    ];
  };

  networking.firewall.extraInputRules = ''
    ip saddr 10.0.0.0/8 tcp dport ${toString port} accept
    ip6 saddr fd2c:f4cb:63be::/48 tcp dport ${toString port} accept
  '';
}
