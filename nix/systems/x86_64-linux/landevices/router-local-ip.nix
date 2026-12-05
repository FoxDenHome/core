{ lib, ... }:
let
  mkDevice =
    name: suffix4: suffix6:
    [
      {
        fqdn = "${name}.foxden.network";
        ttl = 30;
        type = "A";
        value = "10.2.${suffix4}";
        horizon = "internal";
      }
    ]
    ++ (
      if suffix6 != "" then
        [
          {
            fqdn = "${name}.foxden.network";
            ttl = 30;
            type = "AAAA";
            value = "fd2c:f4cb:63be:2::${suffix6}";
            horizon = "internal";
          }
        ]
      else
        [ ]
    );
in
{
  config.foxDen.dns.records = lib.flatten [
    (mkDevice "gateway" "0.1" "1")
    # The UniFi console (Dream Machine Pro Max) is the gateway
    (mkDevice "unifi" "0.1" "1")
    # TODO: E-Mail uses IP-based auth, but IPv6 has RA provided dyanmic IPv6 which is prefers to use...
    (mkDevice "mailer" "0.1" "") # "1")
    (mkDevice "dns" "0.1" "1")
    (mkDevice "ntp" "0.1" "1")
    (mkDevice "ntpi" "1.123" "17b")
  ];
}
