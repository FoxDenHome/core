{ ... }:
{
  foxDen.services.foxcompute-agent = {
    description = "NAS, CI runners and game servers. Many threads and much memory, but slow cores: for wide builds and big data, not for single-threaded work.";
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
