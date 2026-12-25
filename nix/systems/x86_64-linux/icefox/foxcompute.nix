{ ... }:
{
  foxDen.services.foxcompute-agent = {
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
