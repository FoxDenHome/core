{ ... }:
{
  foxDen.services.foxcompute-agent = {
    description = "Doridian's desktop: the fastest machine, but someone sits at it, and it may be turned off.";
    tags = [ "workstation" ];
    priority = 0.7;
    reserve = {
      threads = 8;
      memoryGB = 24;
    };
  };
}
