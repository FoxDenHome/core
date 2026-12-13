{ nixpkgs, ... }:
let
  isNativeVLAN = vlan: vlan < 16;

  # The gateway (the UniFi console), IPv4 first
  mkNameservers =
    vlan:
    if isNativeVLAN vlan then
      [
        "10.${toString vlan}.0.1"
        "fd2c:f4cb:63be:${toString vlan}\::1"
      ]
    else
      [ ];

  # Same as DHCP hands out: tinytime on LAN, then the gateway
  mkTimeServers =
    vlan:
    if isNativeVLAN vlan then
      (if vlan == 1 || vlan == 2 then [ "10.${toString vlan}.0.123" ] else [ ])
      ++ [ "10.${toString vlan}.0.1" ]
    else
      [ ];

  mkRoutes =
    vlan:
    if isNativeVLAN vlan then
      [
        {
          Destination = "0.0.0.0/0";
          Gateway = "10.${toString vlan}.0.1";
        }
      ]
    else
      [ ];
in
{
  inherit mkNameservers mkTimeServers mkRoutes;

  mkVlanHost = (
    ifcfg: vlan: cfg:
    let
      driver = ifcfg.defaultDriver or "bridge";
      commonConfig = {
        mtu = ifcfg.mtu;
        vlan = vlan;
      };
    in
    {
      nameservers = mkNameservers vlan;
      interfaces.default = nixpkgs.lib.recursiveUpdate {
        driver = {
          name = driver;
          sriov = {
            root = ifcfg.interface;
            rootPvid = ifcfg.pvid;
          }
          // commonConfig;
          bridge = {
            bridge = ifcfg.interface;
          }
          // commonConfig;
          macvlan = {
            root = ifcfg.interface;
            rootPvid = ifcfg.pvid;
          }
          // commonConfig;
          ipvlan = {
            root = ifcfg.interface;
            rootPvid = ifcfg.pvid;
          }
          // commonConfig;
        };
        routes = mkRoutes vlan;
      } cfg;
    }
  );
}
