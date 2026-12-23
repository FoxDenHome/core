{ nixpkgs, ... }:
let
  lib = nixpkgs.lib;

  ula = "fd2c:f4cb:63be";

  # The internal routers. Each one's own addresses use its index as host part
  # (10.<vlan>.1.<index>, <ula>:<vlan>::10<index>) and it hands out its own
  # half of every redundant VLAN's DHCP range.
  routers = {
    router = {
      index = 1;
    };
    router-backup = {
      index = 2;
    };
  };

  # Addresses held by whichever router is VRRP master, as 10.<vlan>.<ipv4> and <ula>:<vlan>::<ipv6>.
  # The gateway VIP also serves DNS, NTP and the mailer.
  vips = [
    {
      name = "gateway";
      vrid = 1;
      ipv4 = "0.1";
      vrid6 = 2;
      ipv6 = "1";
    }
  ];

  # A VLAN of the 10.<id>.0.0/16 + <ula>:<id>::/64 plan, served by both routers
  # behind the VIPs above.
  mkPlanVlan =
    {
      name,
      id,
      mtu ? 9000,
      native ? false,
      ipv6 ? true,
      leaseTime ? "1h",
      interfaceList ? "iface-${name}",
      # Preferred NTP servers handed out over DHCPv4/DHCPv6, ahead of the routers
      ntp ? [ ],
      ntp6 ? [ ],
      # The gateway reflects mDNS between all VLANs that set this (AirPlay,
      # HomeKit, printers, ... across lan and iot)
      mdns ? false,
      # Network boot, as { server, filename }: the TFTP server and file DHCP
      # points the firmware at
      netboot ? null,
    }:
    let
      net = "10.${toString id}";
      net6 = "${ula}:${toString id}:";
      gateway = "${net}.0.1";
      # Each router's own address in index order, as fallback for when VRRP breaks
      sortedRouters = lib.sort (a: b: a.index < b.index) (lib.attrValues routers);
      routerAddrs = map (router: "${net}.1.${toString router.index}") sortedRouters;
      routerAddrs6 = map (router: "${net6}:10${toString router.index}") sortedRouters;
    in
    {
      inherit
        name
        mtu
        native
        leaseTime
        interfaceList
        mdns
        netboot
        ;
      vlanId = id;
      ipv4 = {
        network = "${net}.0.0/16";
        inherit gateway;
        dns = lib.unique ([ gateway ] ++ routerAddrs);
        ntp = ntp ++ routerAddrs;
        domain = "foxden.network";
      };
      ipv6 =
        if ipv6 then
          {
            network = "${net6}:/64";
            dns = [ "${net6}:1" ] ++ routerAddrs6;
            ntp = ntp6 ++ routerAddrs6;
          }
        else
          null;
      vips = map (
        vip:
        {
          inherit (vip) name vrid;
          ipv4 = "${net}.${vip.ipv4}";
        }
        // lib.optionalAttrs (ipv6 && vip ? vrid6) {
          inherit (vip) vrid6;
          ipv6 = "${net6}:${vip.ipv6}";
        }
      ) vips;
      routers = lib.mapAttrs (
        _: router:
        let
          idx = router.index;
          poolStart = 50 + 50 * idx;
        in
        {
          ipv4 = "${net}.1.${toString idx}/16";
          ipv6 = if ipv6 then "${net6}:10${toString idx}/64" else null;
          pool = "${net}.${toString poolStart}.0-${net}.${toString (poolStart + 49)}.255";
        }
      ) routers;
    };

  vlans = [
    (mkPlanVlan {
      name = "mgmt";
      id = 1;
      native = true;
      ntp = [ "10.1.0.123" ];
      ntp6 = [ "${ula}:1::7b" ];
    })
    (mkPlanVlan {
      name = "lan";
      id = 2;
      leaseTime = "1d";
      ntp = [ "10.2.0.123" ];
      ntp6 = [ "${ula}:2::7b" ];
      mdns = true;
      # The router's own pxe app (landevices/udm-apps.nix, pxe/README.md)
      netboot = {
        server = "10.2.2.5";
        filename = "ipxe.efi";
      };
    })
    # Smart home devices and HomeAssistant, which controls them. lan reaches
    # into it, it doesn't reach back (landevices/iot-firewall.nix)
    (mkPlanVlan {
      name = "iot";
      id = 3;
      leaseTime = "1d";
      mdns = true;
    })
    (mkPlanVlan {
      name = "lab";
      id = 4;
    })
    (mkPlanVlan {
      name = "security";
      id = 5;
    })
    (mkPlanVlan {
      name = "hypervisor";
      id = 6;
    })
    (mkPlanVlan {
      name = "retro";
      id = 51;
      mtu = 1500;
      ipv6 = false;
    })
    # Cursed Silicon's homelab network, see bengalfox/cghmn.nix
    {
      name = "cghmn";
      vlanId = 2001;
      mtu = 1280;
      native = false;
      leaseTime = "1h";
      interfaceList = "iface-cghmn";
      mdns = false;
      netboot = null;
      ipv4 = {
        network = "100.68.41.0/24";
        gateway = "100.68.41.1";
        dns = [ "100.68.41.1" ];
        ntp = null;
        domain = null;
      };
      ipv6 = null;
      vips = [ ];
      routers = lib.mapAttrs (_: router: {
        ipv4 = "100.68.41.${toString router.index}/24";
        ipv6 = null;
        pool = if router.index == 1 then "100.68.41.200-100.68.41.250" else null;
      }) routers;
    }
  ];

  # Addresses on the routers' non-VLAN interfaces. "local" ones are in the
  # local-ip address list, which the "Local forward" NAT rule matches on.
  mkAddresses =
    router:
    let
      idx = toString router.index;
    in
    [
      {
        interface = "lo";
        address = "${ula}::${idx}/128";
        local = false;
      }
      {
        interface = "wg-vpn";
        address = "10.100.0.1/16";
        local = true;
      }
      {
        interface = "wg-vpn";
        address = "${ula}::a64:1/112";
        local = true;
      }
      {
        interface = "wg-s2s";
        address = "10.99.1.${idx}/16";
        local = true;
      }
      {
        interface = "wg-s2s";
        address = "${ula}::a63:10${idx}/112";
        local = true;
      }
      # Faux external address, see the "Local faux external ingress" NAT rule
      {
        interface = "vlan-lan";
        address = "10.2.6.${idx}/24";
        local = false;
      }
      {
        interface = "wg-s2s";
        address = "10.99.0.1/32";
        local = true;
      }
    ]
    ++ lib.optionals (router.index == 1) [
      {
        interface = "wg-cghmn";
        address = "100.65.0.41/32";
        local = false;
      }
    ];
in
{
  inherit routers vips vlans;

  mkConfig = {
    inherit vlans;
    routers = lib.mapAttrs (
      _: router:
      router
      // {
        addresses = mkAddresses router;
      }
    ) routers;
  };
}
