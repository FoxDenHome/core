# What foxden-install sets up from nothing (modules/nixos/install.nix)
{ foxDenLib, ... }:
{
  foxDen.install = foxDenLib.install.workstation {
    serial = "S7DSNJ0X117663L";
    espUUID = "A088-F197";
    luksUUID = "109b3c9d-376a-478b-95f0-aa2c1e77c673";
  };
}
