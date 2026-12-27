# Who pushes updates to the hosts (.forgejo/workflows/deploy.yml), for modules/nixos/deploy
# and modules/darwin/deploy.nix
{ ... }:
{
  # The Forgejo runners' job containers
  pusherSubnets = [
    "10.6.11.0/24"
    "fd2c:f4cb:63be:6::b00/120"
  ];
  # May only run the update
  authorizedKey = "command=\"/etc/foxden/nixos/update.sh\" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPe7TWvlE5VP9fn5YBHE0qsYZpD4Ev0He2aTUWHJBo2y nixpush";
}
