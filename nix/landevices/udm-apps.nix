# The apps on the UniFi console (nix/modules/lib/udm.nix, deployed by
# unifi/unifi.py apps). Each has its own address on lan, on a veth bridged into
# br2, so these are ordinary hosts to DNS, the firewall and port forwards.
{ lib, ... }:
let
  mkApp = intf: {
    interfaces.default = {
      driver.name = "null";
    }
    // intf;
  };

  foxmail = "10.2.2.2";
  dashboard = "10.2.2.3";
  upsguard = "10.2.2.4";
  status = "status.foxden.network";
in
{
  config.foxDen.hosts.hosts = {
    foxingress = mkApp {
      dns.fqdns = [ "foxingress.foxden.network" ];
      mac = "02:fd:00:02:02:01";
      addresses = [
        "10.2.2.1/16"
        "fd2c:f4cb:63be:2::a02:201/64"
      ];
      firewall = {
        portForwards = [
          {
            protocol = "tcp";
            port = 80;
          }
          {
            protocol = "tcp";
            port = 443;
          }
          {
            protocol = "udp";
            port = 443;
          }
        ];
        ingressAcceptRules = [
          {
            protocol = "tcp";
            port = 9001;
            comment = "foxingress-metrics";
          }
        ];
      };
    };

    # IPv4 only: foxMail authenticates senders by address, and clients reaching
    # it over IPv6 would come from their SLAAC addresses
    foxmail = mkApp {
      dns.fqdns = [ "mailer.foxden.network" ];
      mac = "02:fd:00:02:02:02";
      addresses = [ "${foxmail}/16" ];
      firewall.ingressAcceptRules = [
        {
          protocol = "tcp";
          port = 2525;
          comment = "foxmail-smtp";
        }
        {
          protocol = "tcp";
          port = 9002;
          comment = "foxmail-http";
        }
      ];
    };

    # Reached from outside through foxIngress (webservice), with its own
    # certificate over DNS-01
    dashboard =
      mkApp {
        dns = {
          fqdns = [ status ];
          dynDns = true;
        };
        mac = "02:fd:00:02:02:03";
        webservice.enable = true;
        addresses = [
          "${dashboard}/16"
          "fd2c:f4cb:63be:2::a02:203/64"
        ];
      }
      // {
        # Interface and host both need it; the dashboard speaks no PROXY protocol
        webservice = {
          enable = true;
          proxyProtocol = false;
        };
      };
  };

  # IPv4 only, as are the UPS and the NVR it talks to. Prometheus, on the same
  # VLAN, reads its metrics on port 9641.
  config.foxDen.hosts.hosts.upsguard = mkApp {
    dns.fqdns = [ "upsguard.foxden.network" ];
    mac = "02:fd:00:02:02:04";
    addresses = [ "${upsguard}/16" ];
  };

  # Network boot for lan: DHCP points at this address (netboot in
  # modules/lib/routers.nix). IPv4 only, as is the DHCP option. No firewall
  # rules, so only lan reaches it.
  config.foxDen.hosts.hosts.pxe = mkApp {
    dns.fqdns = [ "pxe.foxden.network" ];
    mac = "02:fd:00:02:02:05";
    addresses = [ "10.2.2.5/16" ];
  };

  config.foxDen.dns.records = [
    {
      fqdn = "_acme-challenge.${status}";
      type = "TXT";
      value = "acme";
      ttl = 300;
      dynDns = true;
      horizon = "external";
    }
  ];

  config.foxDen.firewall.rules = [
    # Outbound mail leaves through the SOCKS5 relay on icefox (icefox/mail-relay.nix)
    {
      table = "filter";
      chain = "forward";
      action = "accept";
      source = foxmail;
      destination = "10.99.2.2";
      protocol = "tcp";
      dstport = 1080;
      comment = "foxmail-relay";
    }
    {
      table = "filter";
      chain = "forward";
      action = "accept";
      source = upsguard;
      destination.host = "ups-rack";
      protocol = "udp";
      dstport = 161;
      comment = "upsguard-snmp";
    }
    {
      table = "filter";
      chain = "forward";
      action = "accept";
      source = upsguard;
      destination.host = "nvr";
      protocol = "tcp";
      dstport = 443;
      comment = "upsguard-nvr";
    }
  ]
  # SNMP, the UniFi APIs, node_exporter and smartctl_exporter of every device
  ++ lib.flatten (
    map
      (
        source:
        [
          {
            table = "filter";
            chain = "forward";
            action = "accept";
            inherit source;
            protocol = "udp";
            dstport = 161;
            comment = "dashboard-snmp";
          }
        ]
        ++
          map
            (port: {
              table = "filter";
              chain = "forward";
              action = "accept";
              inherit source;
              protocol = "tcp";
              dstport = port;
              comment = "dashboard-poll";
            })
            [
              443
              9100
              9633
            ]
      )
      [
        dashboard
        "fd2c:f4cb:63be:2::a02:203"
      ]
  );
}
