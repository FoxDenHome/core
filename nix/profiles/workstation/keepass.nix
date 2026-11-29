# Opens and unlocks the KeePassXC database at login with its password sealed to
# the TPM (PCR 7, the Secure Boot state), like FoxDenHome/keepass-unlocker did on
# Arch. Seal it (again) with `keepass-unlocker-enroll`. Without a usable credential
# KeePassXC just asks for the password.
#
# Not a --user credential: those always need the host key too, and systemd won't
# use one while /var/lib/systemd is on tmpfs. TPM-only, decrypted by doridian
# (group tss) from a file in their 0700 home, keeps it about as private.
{ pkgs, ... }:
let
  db = "$HOME/Sync/KeePass/Passwords.kdbx";
  cred = "$HOME/.tpm/keepassxc";

  unlocker = pkgs.writeShellApplication {
    name = "keepass-unlocker";
    runtimeInputs = [ pkgs.keepassxc ];
    text = ''
      if pw=$(systemd-creds decrypt "${cred}" -); then
        exec keepassxc --pw-stdin "${db}" <<<"$pw"
      fi
      echo "Could not unseal ${cred}, run keepass-unlocker-enroll" >&2
      exec keepassxc "${db}"
    '';
  };

  enroll = pkgs.writeShellApplication {
    name = "keepass-unlocker-enroll";
    text = ''
      mkdir -p "$(dirname "${cred}")"
      umask 077
      systemd-ask-password -n "KeePassXC database password:" |
        systemd-creds --with-key=tpm2 --tpm2-pcrs=7 encrypt - "${cred}"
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
