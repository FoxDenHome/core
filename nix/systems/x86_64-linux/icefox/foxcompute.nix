{ ... }:
{
  foxDen.services.foxcompute-agent = {
    description = "Offsite (OVH, Canada), full of public services and a VM: next to no memory to spare. For small things that need to run outside of home.";
    tags = [
      "offsite"
      "server"
    ];
    priority = 0.3;
    # Its services have public addresses, which untrusted claims would reach from inside
    logins.untrusted = false;
    reserve = {
      threads = 8;
      memoryGB = 27;
    };
  };
}
