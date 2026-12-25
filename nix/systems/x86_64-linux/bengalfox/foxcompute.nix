{ ... }:
{
  foxDen.services.foxcompute-agent = {
    tags = [ "server" ];
    reserve = {
      threads = 16;
      memoryGB = 128;
    };
    disks = [
      "/nix"
      "/mnt/zssd"
      "/tmp"
    ];
  };
}
