# doridian's home-manager on workstations: packages and user services. The dotfiles
# (fish, git, ssh, tmux, wezterm, ...) come from modules/nixos/users/doridian.nix.
{ ... }:
{
  foxDen.dotfiles.endpoint = true;

  home-manager = {
    useUserPackages = true;

    users.doridian =
      { lib, pkgs, ... }:
      {
        services = {
          syncthing.enable = true;
          ssh-tpm-agent.enable = true;
          # A plain agent ($XDG_RUNTIME_DIR/ssh-agent) for keys the TPM can't
          # hold: KeePassXC adds its keys here (keepass.nix), like the device
          # (AP-level) authentication key of the UniFi gear. ssh-tpm-agent stays
          # SSH_AUTH_SOCK and falls back to this one (-A), so both are offered.
          ssh-agent.enable = true;
        };

        # The ssh-tpm-agent module only sets SSH_TPM_AUTH_SOCK; make it the agent
        # for the graphical session (environment.d) and login shells
        systemd.user.sessionVariables.SSH_AUTH_SOCK = "$XDG_RUNTIME_DIR/ssh-tpm-agent.sock";
        home.sessionVariables.SSH_AUTH_SOCK = "$XDG_RUNTIME_DIR/ssh-tpm-agent.sock";

        home.packages = with pkgs; [
          # Desktop
          audacity
          chromium
          # Vencord built in; its settings stay in ~/.config/Vencord
          (
            let
              vencordDiscord = discord.override { withVencord = true; };
            in
            # Discord 1.0.171 dropped the legacy module updater: with no updater it
            # only finds its modules via build_info.json's localModulesRoot, which
            # nixpkgs doesn't set ("Cannot find module 'discord_desktop_core'")
            vencordDiscord.override {
              unwrappedDiscord = vencordDiscord.unwrappedDiscord.overrideAttrs (old: {
                postInstall = (old.postInstall or "") + ''
                  info=$out/opt/Discord/resources/build_info.json
                  ${lib.getExe pkgs.jq} --arg root "$out/opt/Discord/modules" \
                    '. + {disableUpdater: true, localModulesRoot: $root}' "$info" > build_info.json
                  install -m444 build_info.json "$info"
                '';
              });
            }
          )
          gajim
          gimp
          inkscape
          kdePackages.kdenlive
          kdePackages.krdc
          kdePackages.kwalletmanager
          keepassxc
          libreoffice
          nheko
          obs-studio
          pavucontrol
          qpwgraph
          helvum
          speedcrunch
          spotify
          sublime4
          telegram-desktop
          thunderbird
          vlc
          vscode
          # Firefox-style tab dragging: reorder in the tab bar, drop onto another
          # window to move the tab there, drop outside every window to split it
          # out into its own, with a preview of the tab under the pointer
          # (native Wayland drag-and-drop; X11 only within a window). And like
          # VS Code: drop near an edge of a pane to split it with that tab
          (wezterm.overrideAttrs (old: {
            patches = (old.patches or [ ]) ++ [ ./wezterm-tab-drag.patch ];
          }))

          # Making things
          kicad
          orca-slicer
          polymath

          # Games
          prismlauncher
          protontricks
          wine-staging
          winetricks
          openmw

          # Radio, hardware hacking
          gqrx
          hackrf
          proxmark3
          esptool
          minicom
          picocom
          lrzsz
          uhubctl
          ptouch-print
          flashprog
          openterface-qt
          yubikey-manager
          pcsc-tools
          opensc

          # Reverse engineering, security
          ghidra
          binwalk
          nmap
          ssh-audit
          sleuthkit
          testdisk

          # Dev
          claude-code
          gh
          forgejo-cli
          git-crypt
          git-lfs
          uv
          python3
          nodejs
          go
          rustup
          # Nix language server and formatter (VS Code's Nix IDE is set up for both)
          nixd
          nixfmt
          # Both wrappers ship cc/c++/ld; gcc's win. Multilib, so -m32 builds link
          # (Fuse64's i386 port host)
          (lib.hiPrio gcc_multi)
          clang_multi
          clang-tools
          gdb
          gnumake
          cmake
          ninja
          meson
          pkg-config
          platformio
          autoconf
          automake
          libtool
          opentofu
          # The bare CLI has no language hosts ("no language plugin 'pulumi-language-nodejs'")
          (pulumi.withPackages (ps: [ ps.pulumi-nodejs ]))
          awscli2
          google-cloud-sdk
          d2
          pandoc

          # CLI
          age
          sops
          jq
          ripgrep
          fd
          file
          tree
          lsof
          yq-go
          _7zz
          unzip
          zip
          unrar
          pv
          pigz
          ncdu
          btop
          hyfetch
          numbat
          doggo
          ldns
          dnsutils
          whois
          mtr
          traceroute
          iperf3
          lftp
          yt-dlp
          restic
          strace
          ltrace
          wl-clipboard
          waypipe
          amdgpu_top
          qemu
          podman-compose
        ];
      };
  };
}
