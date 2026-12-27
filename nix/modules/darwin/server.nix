# A Mac that runs unattended, with the lid closed
{ config, lib, ... }:
{
  options.foxDen.server.enable = lib.mkEnableOption "never sleeping";

  config = lib.mkIf config.foxDen.server.enable {
    # disablesleep is what keeps a laptop awake with its lid closed and no display
    system.activationScripts.power.text = lib.mkAfter ''
      /usr/bin/pmset -a sleep 0 disksleep 0 standby 0 powernap 0 womp 1 disablesleep 1
    '';
  };
}
