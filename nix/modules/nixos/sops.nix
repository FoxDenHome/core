{
  lib,
  config,
  sops-nix,
  ...
}:
let
  sharedSopsFile = ../../secrets/shared.yaml;

  mkIfAvailable = lib.mkIf config.foxDen.sops.available;
  mkGithubTokenPath = config.sops.secrets."github-token-env".path;
in
{
  imports = [
    sops-nix.nixosModules.sops
  ];

  options.foxDen.sops.available = lib.mkEnableOption "Enable sops-nix usage";

  config = lib.mkMerge [
    {
      lib.foxDen.sops = {
        inherit mkIfAvailable mkGithubTokenPath sharedSopsFile;
      };
    }
    (mkIfAvailable {
      # Read the host keys from /nix/persist directly: neededForUsers secrets are
      # decrypted in the initrd activation, before impermanence bind-mounts them
      # into /etc/ssh, so the default paths don't exist yet and users get no password.
      sops.age.sshKeyPaths = lib.map (key: "/nix/persist/system${key.path}") (
        lib.filter (key: key.type == "ed25519") config.services.openssh.hostKeys
      );
      # .sops.yaml has no PGP recipients
      sops.gnupg.sshKeyPaths = [ ];

      sops.secrets."root-password-hash" = {
        neededForUsers = true;
      };

      sops.secrets."github-token-env" = {
        sopsFile = sharedSopsFile;
      };

      users.mutableUsers = false;

      users.users.root.hashedPasswordFile = config.sops.secrets."root-password-hash".path;

      nix.extraOptions = ''
        !include ${config.sops.secrets."nix-config".path}
      '';
      sops.secrets."nix-config" = {
        sopsFile = sharedSopsFile;
      };
    })
  ];
}
