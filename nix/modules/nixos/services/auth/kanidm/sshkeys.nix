{
  lib,
  config,
  ...
}:
let
  cfg = config.foxDen.services.kanidm;
in
{
  options.foxDen.services.kanidm.sshKeysOnly = lib.mkEnableOption ''
    taking only SSH authorized keys from Kanidm. Users stay local (no NSS, PAM or
    kanidm-unixd): sshd asks the server directly, as Kanidm's anonymous account.
    Replaces foxDen.services.kanidm.login'';

  config = lib.mkIf cfg.sshKeysOnly {
    assertions = [
      {
        assertion = !cfg.login;
        message = "foxDen.services.kanidm.sshKeysOnly replaces foxDen.services.kanidm.login; disable that";
      }
    ];

    # sshd refuses an AuthorizedKeysCommand under the group-writable /nix/store
    security.wrappers."kanidm_ssh_authorizedkeys_direct" = {
      source = "${config.services.kanidm.package}/bin/kanidm_ssh_authorizedkeys_direct";
      owner = "root";
      group = "root";
    };

    services.openssh = {
      authorizedKeysCommand = "/run/wrappers/bin/kanidm_ssh_authorizedkeys_direct -H ${config.services.kanidm.client.settings.uri} -D anonymous %u";
      authorizedKeysCommandUser = "nobody";
    };
  };
}
