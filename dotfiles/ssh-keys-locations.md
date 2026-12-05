TPM:
- https://auth.foxden.network/ui/update_credentials
- https://github.com/settings/keys
- https://codeberg.org/user/settings/keys
- router.foxden.network ssh (root's authorized_keys, by hand: UniFi OS has no setting for it, and a firmware update may reset it)
- nvr.foxden.network ssh (same)

KeePassXC (added to the plain ssh-agent at `$XDG_RUNTIME_DIR/ssh-agent`, which ssh-tpm-agent falls back to):
- UniFi device (AP-level) SSH authentication
