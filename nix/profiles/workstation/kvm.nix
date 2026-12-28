# NetCmdr (netcmdr/) for the rack's KVM switch: `netcmdr-view --host kvm-rack.foxden.network`.
# The switch only sends its own certificate, not the intermediate that signed it, so
# these are trusted, too. Let's Encrypt may use any of them for a renewal.
{ lib, pkgs, ... }:
let
  intermediates = pkgs.concatText "letsencrypt-rsa-intermediates.pem" (
    lib.mapAttrsToList
      (
        name: hash:
        pkgs.fetchurl {
          url = "https://letsencrypt.org/certs/gen-y/int-${name}.pem";
          inherit hash;
        }
      )
      {
        yr1 = "sha256-1e/CQ0Ru+GXA4WXrGVii8GjJUUqhcjhwG9b3rZAlPOc=";
        yr2 = "sha256-9QRmNEL3phkSfo4SIUpYoZhZmYbUq0LiJYfSKvfp5+s=";
        yr3 = "sha256-iTUIWnsAkK8yfWkZMOlI62G5yX+3UIDOp/iXXXsSOjA=";
      }
  );
in
{
  environment.systemPackages = [
    (pkgs.symlinkJoin {
      name = "netcmdr-workstation";
      paths = [ pkgs.netcmdr ];
      nativeBuildInputs = [ pkgs.makeWrapper ];
      postBuild = ''
        for bin in $out/bin/*; do
          wrapProgram "$bin" --set-default NETCMDR_CA_FILE ${intermediates}
        done
      '';
    })
  ];
}
