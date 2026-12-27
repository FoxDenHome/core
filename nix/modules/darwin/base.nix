# What modules/nixos/{base,maintenance,packages}.nix do for the NixOS hosts, for Macs
{
  config,
  lib,
  pkgs,
  hostName,
  home-manager,
  ...
}:
{
  imports = [ home-manager.darwinModules.home-manager ];

  nixpkgs = {
    config.allowUnfree = true;
    # Our packages that Macs use
    overlays = [
      (
        final: _:
        lib.genAttrs [ "foxcompute" "foxden-dotfiles" ] (
          name:
          import ../../packages/${name}/package.nix {
            pkgs = final;
            inherit (final) lib;
          }
        )
      )
    ];
  };
  home-manager.useGlobalPkgs = true;

  networking = {
    computerName = hostName;
    localHostName = hostName;
  };
  time.timeZone = "America/Los_Angeles";

  nix = {
    settings = {
      experimental-features = [
        # secrets/shared.yaml's nix-config sets impure-env
        "configurable-impure-env"
        "nix-command"
        "flakes"
      ];
      keep-derivations = true;
      keep-outputs = true;
    };
    daemonProcessType = "Background";
    gc = {
      automatic = true;
      options = "--delete-older-than 30d";
      interval = [
        {
          Day = 1;
          Hour = 5;
          Minute = 0;
        }
      ];
    };
    # Not auto-optimise-store, which isn't reliable on macOS
    optimise = {
      automatic = true;
      interval = [
        {
          Day = 4;
          Hour = 5;
          Minute = 0;
        }
      ];
    };
  };

  # macOS's own sshd
  services.openssh = {
    enable = true;
    # The first value counts, and macOS's own file comes after this
    prependConfig = ''
      PasswordAuthentication no
      KbdInteractiveAuthentication no
      PermitRootLogin no
    '';
    allowUsers = [ "doridian" ];
  };

  programs = {
    fish.enable = true;
    zsh.enable = true;
  };

  environment.systemPackages = with pkgs; [
    age
    btop
    curl
    git
    htop
    jq
    mosh
    ncdu
    openssl
    rsync
    screen
    ssh-to-age
    tmux
    wget
  ];

  # An update that restarts the machine is for a person to start
  system.defaults.SoftwareUpdate.AutomaticallyInstallMacOSUpdates = false;

  # Compilers, SDK and git from Apple, which much that isn't built with Nix expects.
  # softwareupdate only offers them while this file exists
  system.activationScripts.postActivation.text = ''
    if ! [ -e /Library/Developer/CommandLineTools/usr/bin/clang ]; then
      echo "installing Apple's command line tools..." >&2
      trigger=/tmp/.com.apple.dt.CommandLineTools.installondemand.in-progress
      touch "$trigger"
      label="$(/usr/sbin/softwareupdate --list 2>/dev/null \
        | sed -n 's/^\* Label: \(Command Line Tools.*\)$/\1/p' | sort -V | tail -n1)" || label=""
      if [ -z "$label" ] || ! /usr/sbin/softwareupdate --install "$label" --verbose >&2; then
        echo "warning: could not install them, the next deploy tries again" >&2
      fi
      rm -f "$trigger"
    fi
  '';

  assertions = [
    {
      assertion = config.nix.enable;
      message = "Macs get their Nix from nix-darwin";
    }
  ];
}
