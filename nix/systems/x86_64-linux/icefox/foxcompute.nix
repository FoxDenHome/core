{ ... }:
{
  foxDen.services.foxcompute-agent = {
    priority = 0.3;
    # Its services have public addresses, which untrusted claims would reach from inside
    logins.untrusted = false;
  };
}
