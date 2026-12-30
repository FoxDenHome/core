# MacBook Pro (M1 Max) with a broken display: runs macOS, for what needs a real Mac
{ ... }:
{
  foxDen.sops.available = true;
  foxDen.server.enable = true;
  foxDen.autoLogin.enable = true;
  foxDen.deploy.push.enable = true;
  foxDen.services.foxcompute-agent.logins.enable = true;
  # Needs its registration in secrets/silverfox.yaml first (README.md, Macs)
  foxDen.services.forgejo-runner.enable = false;

  system.stateVersion = 7;
}
