# plsrdp (plsrdp/): Plasma sessions from the login screen on, in the browser at
# https://fennec.foxden.network/. With takeover, one desktop moves between the monitors
# and the browser (plsrdp/docs/spikes/S7.md). LAN and VPN only: fennec has no public address and
# nothing forwards to it, and the firewall only lets the FoxDen ranges in.
{ ... }:
let
  port = 3433;
in
{
  services.plsrdp = {
    enable = true;
    inherit port;
    allowedUsers = [ "doridian" ];
    conflictPolicy = "takeover";
    openFirewall = false;
  };

  networking.firewall.extraInputRules = ''
    ip saddr 10.0.0.0/8 tcp dport ${toString port} accept
    ip6 saddr fd2c:f4cb:63be::/48 tcp dport ${toString port} accept
  '';
}
