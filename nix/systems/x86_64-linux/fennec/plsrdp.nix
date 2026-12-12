# plsrdp (FoxDen/plsrdp): Plasma sessions from the login screen on, in the browser at
# https://fennec.foxden.network/. LAN and VPN only: fennec has no public address and
# nothing forwards to it, and the firewall only lets the FoxDen ranges in.
{ plsrdp, ... }:
let
  port = 3433;
in
{
  imports = [ plsrdp.nixosModules.default ];

  services.plsrdp = {
    enable = true;
    inherit port;
    allowedUsers = [ "doridian" ];
    openFirewall = false;
  };

  networking.firewall.extraInputRules = ''
    ip saddr 10.0.0.0/8 tcp dport ${toString port} accept
    ip6 saddr fd2c:f4cb:63be::/48 tcp dport ${toString port} accept
  '';
}
