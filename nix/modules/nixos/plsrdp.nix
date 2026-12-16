# plsrdp's NixOS module (services.plsrdp, off unless enabled), with the packages built
# from plsrdp/ (nix/packages/plsrdp). fennec enables it (fennec/plsrdp.nix).
{ lib, pkgs, ... }:
{
  imports = [ ../../../plsrdp/nix/module.nix ];

  services.plsrdp = {
    package = lib.mkDefault pkgs.plsrdp;
    webPackage = lib.mkDefault pkgs.plsrdp.web;
  };
}
