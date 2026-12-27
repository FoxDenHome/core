# Like modules/nixos/sops.nix: secrets are decrypted with the SSH host key
{
  config,
  lib,
  sops-nix,
  ...
}:
let
  mkIfAvailable = lib.mkIf config.foxDen.sops.available;
in
{
  imports = [ sops-nix.darwinModules.sops ];

  options.foxDen.sops.available = lib.mkEnableOption "Enable sops-nix usage";

  config = mkIfAvailable {
    sops.age.sshKeyPaths = [ "/etc/ssh/ssh_host_ed25519_key" ];
    # .sops.yaml has no PGP recipients
    sops.gnupg.sshKeyPaths = [ ];

    # GitHub token, against its rate limit
    sops.secrets."nix-config".sopsFile = ../../secrets/shared.yaml;
    nix.extraOptions = ''
      !include ${config.sops.secrets."nix-config".path}
    '';
  };
}
