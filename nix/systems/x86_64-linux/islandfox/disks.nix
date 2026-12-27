# What foxden-install sets up from nothing (modules/nixos/install.nix)
{ foxDenLib, ... }:
{
  foxDen.install = foxDenLib.install.server {
    serials = [
      "S6B0NG0R405857X"
      "S4J4NG0M710514D"
    ];
    raidUUID = "44bb6487:5f9e160b:901236f6:191fb9b4";
  };
}
