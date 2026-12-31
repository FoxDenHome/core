# Desktops and laptops: KDE Plasma, NetworkManager, local users (see users.nix)
{
  config,
  lib,
  pkgs,
  ...
}:
let
  luksUuid = lib.removePrefix "/dev/disk/by-uuid/" config.boot.initrd.luks.devices.primary.device;
in
{
  imports = [
    ./apple.nix
    ./camera.nix
    ./dev.nix
    ./home.nix
    ./keepass.nix
    ./kernel.nix
    ./kvm.nix
    ./panels.nix
    ./theme.nix
    ./udev.nix
    ./users.nix
    ./vpn.nix
    ./firefox.nix
  ];

  # On the LAN behind the routers; their DHCP/DNS entries live in landevices/workstations.nix
  foxDen.hosts.gateway = "router";

  foxDen.boot.secure = true;
  # The ESPs are 512M, and a CachyOS UKI is about 80M
  foxDen.boot.keepGenerations = 1;

  hardware.enableRedistributableFirmware = true;
  hardware.cpu.amd.updateMicrocode = true;
  boot.kernelModules = [ "kvm-amd" ];

  # Fall back to the passphrase when no TPM2 key is enrolled (systemd-cryptenroll)
  boot.initrd.luks.devices.primary = {
    allowDiscards = true;
    crypttabExtraOpts = [ "tpm2-device=auto" ];
  };

  fileSystems."/" = {
    device = "none";
    fsType = "tmpfs";
    options = [ "mode=755" ];
  };

  fileSystems."/nix" = {
    device = "/dev/main/nix";
    fsType = "xfs";
  };

  swapDevices = [ { device = "/dev/main/swap"; } ];

  # UDisks doesn't count LVM volumes on LUKS as system devices, so Dolphin offers to
  # unmount /nix (and to lock its LUKS container). Hide the whole stack from UDisks.
  services.udev.extraRules = ''
    ENV{DM_VG_NAME}=="main", ENV{UDISKS_IGNORE}="1"
    ENV{DM_NAME}=="primary", ENV{UDISKS_IGNORE}="1"
    ENV{ID_FS_UUID}=="${luksUuid}", ENV{UDISKS_IGNORE}="1"
  '';

  # Server-sized defaults from base.nix (swappiness 0, 512M min_free) don't fit a
  # desktop. The TCP tuning in network.nix is what the Arch installs used already.
  boot.kernel.sysctl = {
    "vm.swappiness" = lib.mkForce 10;
    "vm.vfs_cache_pressure" = 50;
    "kernel.keys.maxbytes" = 52428800;
    "kernel.keys.maxkeys" = 20000;
    # IDEs (VS Code, JetBrains) and file sync watch every directory in a tree
    "fs.inotify.max_user_instances" = 8192;
    "fs.inotify.max_user_watches" = 4194304;
    "fs.inotify.max_queued_events" = 65536;
    "net.ipv4.ip_unprivileged_port_start" = lib.mkForce 64;
  };

  # systemd defaults the soft open-file limit to 1024 for services and user units
  # (base.nix's PAM limits only reach login sessions); raise it to the hard limit
  systemd.settings.Manager.DefaultLimitNOFILE = "524288:524288";
  systemd.user.settings.Manager.DefaultLimitNOFILE = "524288:524288";

  networking = {
    useNetworkd = false;
    # No IPv6 temporary addresses: they pile up (with UniFi's stale ULAs) and make
    # hosts hard to follow. The NM default also covers profiles added by hand.
    tempAddresses = "disabled";
    networkmanager = {
      enable = true;
      dns = "systemd-resolved";
      settings.connection."ipv6.ip6-privacy" = 0;
      # Always the hardware MAC on wifi (scans still randomize)
      wifi.macAddress = "permanent";
    };
    # Desktop software (Syncthing, casting, games, UPnP, dev servers) listens on all
    # kinds of high ports, so only the low ones, where the system services are, are closed
    firewall =
      let
        highPorts = [
          {
            from = 4096;
            to = 65535;
          }
        ];
      in
      {
        allowedTCPPortRanges = highPorts;
        allowedUDPPortRanges = highPorts;
        # Discovery (SSDP, mDNS, WS-Discovery, ...) on any port, as conntrack doesn't match
        # it to anything we sent. Without the IGMP queries, switches that snoop IGMP stop
        # sending us our groups after a few minutes (IPv6's MLD is let in with ICMPv6).
        extraInputRules = ''
          fib daddr type { broadcast, multicast } meta l4proto { udp, igmp } accept
        '';
      };
  };

  services = {
    resolved.enable = true;

    desktopManager.plasma6.enable = true;
    displayManager.plasma-login-manager.enable = true;

    pipewire = {
      enable = true;
      alsa.enable = true;
      alsa.support32Bit = true;
      pulse.enable = true;
    };

    printing.enable = true;
    avahi = {
      enable = true;
      nssmdns4 = true;
    };
    saned.enable = true;

    power-profiles-daemon.enable = true;
    upower.enable = true;
    pcscd.enable = true;
    flatpak.enable = true;
    rshim.enable = true;
    hardware.openrgb.enable = true;
    ratbagd.enable = true;
    # Used by polkit, run0, su and the lock screen, not by first login (login PAM)
    fprintd.enable = true;
  };

  hardware = {
    bluetooth.enable = true;
    graphics = {
      enable = true;
      enable32Bit = true;
    };
    logitech.wireless.enable = true;
    sane.enable = true;
  };

  security = {
    rtkit.enable = true;
    tpm2 = {
      enable = true;
      pkcs11.enable = true;
      tctiEnvironment.enable = true;
    };
    # fprintd puts fingerprint into every PAM service. Like on Arch, keep it
    # only for unlocking and elevating: the lock screen (kde-fingerprint),
    # vlock, polkit, run0 and su. First login (plasmalogin substacks login, and
    # the TTY) needs the password to unlock KWallet, and pam_fprintd would block
    # on the reader before it; the rest have no use for a finger.
    pam.services =
      lib.genAttrs
        [
          "login"
          "sshd"
          "systemd-user"
          "runuser"
          "runuser-l"
          "cups"
          "passwd"
          "chpasswd"
          "chsh"
          "chfn"
          "useradd"
          "userdel"
          "usermod"
          "groupadd"
          "groupdel"
          "groupmems"
          "groupmod"
        ]
        (_: {
          fprintAuth = false;
        });
  };

  virtualisation = {
    libvirtd = {
      enable = true;
      qemu.swtpm.enable = true;
    };
    podman = {
      enable = true;
      dockerCompat = true;
    };
    waydroid.enable = true;
  };

  programs = {
    firefox.enable = true;
    kdeconnect.enable = true;
    # ssh-tpm-agent runs SSH_ASKPASS for key PINs. Plasma sets askPassword to
    # ksshaskpass, but it's only exported when enabled, and that defaults to
    # services.xserver.enable (off on Wayland), leaving SSH_ASKPASS=""
    ssh.enableAskPassword = true;
    virt-manager.enable = true;
    steam = {
      enable = true;
      gamescopeSession.enable = true;
      extraCompatPackages = [ pkgs.proton-ge-bin ];
    };
    gamescope.enable = true;
    wireshark = {
      enable = true;
      package = pkgs.wireshark;
    };
    appimage = {
      enable = true;
      binfmt = true;
      # Libraries the default FHS env lacks that some AppImages need; this set is what
      # the DRIVECLUB PC port's bundled FFmpeg, libbluray, librsvg and libzmq link against.
      package = pkgs.appimage-run.override {
        extraPkgs =
          pkgs: with pkgs; [
            # Debian-built binaries want libbz2.so.1.0, but nixpkgs' libbz2 has SONAME
            # libbz2.so.1, so the FHS env's ld.so.cache has no entry for that name
            (runCommand "libbz2-debian-soname" { nativeBuildInputs = [ patchelf ]; } ''
              mkdir -p $out/lib
              install -m755 ${lib.getLib bzip2}/lib/libbz2.so.1.0.* $out/lib/libbz2-debian-soname.so.1.0
              patchelf --set-soname libbz2.so.1.0 $out/lib/libbz2-debian-soname.so.1.0
            '')
            gnutls
            libssh
            libva
            libwebp
            libxml2
            openjpeg
            zstd
          ];
      };
    };
  };

  fonts.packages = with pkgs; [
    liberation_ttf
    nanum
    nerd-fonts.symbols-only
    noto-fonts
    noto-fonts-cjk-sans
    noto-fonts-color-emoji
  ];
  # nanum's Eco fonts have holes in every glyph, to save ink. As a fallback (which
  # wezterm's tab bar took them as, for symbols like ◐) they look like noise
  fonts.fontconfig.localConf = ''
    <?xml version="1.0"?>
    <!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">
    <fontconfig>
      <selectfont>
        <rejectfont><glob>*/NanumGothicEco*</glob></rejectfont>
        <rejectfont><glob>*/NanumMyeongjoEco*</glob></rejectfont>
      </selectfont>
    </fontconfig>
  '';

  environment.systemPackages = with pkgs; [
    efibootmgr
    exfatprogs
    dosfstools
    lvm2
    nvme-cli
    tpm2-tools
    sbctl
    wireguard-tools
    cifs-utils
    nfs-utils
    # packages/driveclub-recomp
    driveclub-recomp
  ];

  environment.persistence."/nix/persist/system".directories = [
    "/etc/NetworkManager/system-connections"
    "/var/lib/NetworkManager"
    "/var/lib/bluetooth"
    "/var/lib/cups"
    "/var/lib/flatpak"
    "/var/lib/fprint"
    "/var/lib/libvirt"
    "/var/lib/waydroid"
    "/var/lib/upower"
    "/var/lib/power-profiles-daemon"
    "/var/lib/systemd/backlight"
    "/var/lib/systemd/rfkill"
    "/var/lib/AccountsService"
    "/var/lib/plasmalogin"
    "/var/lib/OpenRGB"
    "/var/lib/sbctl"
    {
      directory = "/var/lib/tpm2-tss";
      mode = "u=rwx,g=rx,o=";
    }
  ];
}
