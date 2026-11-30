# doridian's home-manager. Dotfiles (fish, git, ssh, tmux, wezterm, ...) stay in
# ~/dotfiles; this only adds packages and user services.
{ config, ... }:
{
  home-manager = {
    useUserPackages = true;
    # A restored home already has files here; move them aside instead of failing activation
    backupFileExtension = "hm-backup";

    users.doridian =
      { pkgs, ... }:
      {
        home.stateVersion = config.system.stateVersion;

        services = {
          syncthing.enable = true;
          ssh-tpm-agent.enable = true;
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
          (discord.override { withVencord = true; })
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
          wezterm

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
          nodejs
          go
          rustup
          clang
          gnumake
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
          whois
          mtr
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
