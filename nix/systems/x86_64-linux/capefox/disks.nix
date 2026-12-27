# What foxden-install sets up from nothing (modules/nixos/install.nix)
{ foxDenLib, ... }:
{
  foxDen.install = foxDenLib.install.workstation {
    serial = "S7KHNU0X749372Y";
    espUUID = "C523-C015";
    luksUUID = "36f40b57-b5bc-44cc-a6c4-af0cd33eecc8";
  };
}
