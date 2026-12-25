{ ... }:
{
  foxDen.services.foxcompute-agent = {
    tags = [ "workstation" ];
    priority = 0.7;
    reserve = {
      threads = 8;
      memoryGB = 24;
    };
  };
}
