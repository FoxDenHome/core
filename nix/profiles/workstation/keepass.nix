# Opens and unlocks the KeePassXC database at login with its password sealed to
# the TPM (PCR 7, the Secure Boot state), like FoxDenHome/keepass-unlocker did on
# Arch. Seal it (again) with `keepass-unlocker-enroll`. Without a usable credential
# KeePassXC just asks for the password.
#
# Sealed with clevis (tpm2 pin), which talks to /dev/tpmrm0 directly as doridian
# (group tss). Not systemd-creds: run unprivileged, it hands decryption to the
# root systemd-creds service, and polkit (io.systemd.credentials.decrypt,
# auth_admin) asks for the user's password on every boot. --user credentials would
# avoid that, but they always need the host key, which doesn't survive reboot
# with /var/lib/systemd on tmpfs. The blob sits in doridian's 0700 home.
{ pkgs, ... }:
let
  db = "$HOME/Sync/KeePass/Passwords.kdbx";
  cred = "$HOME/.tpm/keepassxc.jwe";

  unlocker = pkgs.writeShellApplication {
    name = "keepass-unlocker";
    runtimeInputs = [
      pkgs.clevis
      pkgs.keepassxc
    ];
    text = ''
      # KeePassXC adds its SSH keys to the agent in SSH_AUTH_SOCK: the plain
      # ssh-agent (home.nix), as ssh-tpm-agent only holds TPM keys
      export SSH_AUTH_SOCK="$XDG_RUNTIME_DIR/ssh-agent"
      if pw=$(clevis decrypt <"${cred}"); then
        exec keepassxc --pw-stdin "${db}" <<<"$pw"
      fi
      echo "Could not unseal ${cred}, run keepass-unlocker-enroll" >&2
      exec keepassxc "${db}"
    '';
  };

  enroll = pkgs.writeShellApplication {
    name = "keepass-unlocker-enroll";
    runtimeInputs = [ pkgs.clevis ];
    text = ''
      mkdir -p "$(dirname "${cred}")"
      umask 077
      systemd-ask-password -n "KeePassXC database password:" |
        clevis encrypt tpm2 '{"pcr_ids":"7"}' >"${cred}"
      echo "Sealed to ${cred}"
    '';
  };
in
{
  home-manager.users.doridian = {
    home.packages = [
      unlocker
      enroll
    ];

    # Same name as the Arch-era entry (which ran /usr/local/bin/keepass-unlocker),
    # so activation moves that one aside
    xdg.configFile."autostart/keepass-unlocker.desktop".text = ''
      [Desktop Entry]
      Type=Application
      Name=KeePassXC (TPM unlock)
      Icon=keepassxc
      Exec=${unlocker}/bin/keepass-unlocker
      Terminal=false
      X-KDE-autostart-phase=2
    '';
  };
}
