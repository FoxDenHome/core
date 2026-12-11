{
  description = "FoxDen NixOS config";

  inputs = {
    # Basics
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

    home-manager = {
      url = "github:nix-community/home-manager";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    impermanence = {
      url = "github:nix-community/impermanence";
      inputs = {
        home-manager.follows = "home-manager";
        nixpkgs.follows = "nixpkgs";
      };
    };
    sops-nix = {
      url = "github:Mic92/sops-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    kanidm-provision = {
      url = "github:oddlama/kanidm-provision";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-parts.follows = "flake-parts";
        nci.inputs = {
          nixpkgs.follows = "nixpkgs";
          parts.follows = "flake-parts";
          dream2nix.inputs.purescript-overlay.inputs.flake-compat.follows = "flake-compat";
        };
        pre-commit-hooks.inputs.flake-compat.follows = "flake-compat";
      };
    };
    nix-cachyos-kernel = {
      url = "github:xddxdd/nix-cachyos-kernel/release";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-compat.follows = "flake-compat";
        flake-parts.follows = "flake-parts";
      };
    };
    # devkitPro toolchains (devkitARM for 3DS homebrew), from dkp's Docker images
    devkitNix = {
      url = "github:bandithedoge/devkitNix";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };

    # Helpers
    systems.url = "github:nix-systems/default";
    flake-utils = {
      url = "github:numtide/flake-utils";
      inputs.systems.follows = "systems";
    };
    flake-compat.url = "github:edolstra/flake-compat";
    flake-parts = {
      url = "github:hercules-ci/flake-parts";
      inputs.nixpkgs-lib.follows = "nixpkgs";
    };
    pyproject-nix = {
      url = "github:pyproject-nix/pyproject.nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    uv2nix = {
      url = "github:pyproject-nix/uv2nix";
      inputs = {
        pyproject-nix.follows = "pyproject-nix";
        nixpkgs.follows = "nixpkgs";
      };
    };
    build-gradle-application = {
      url = "github:raphiz/buildGradleApplication";
      inputs = {
        systems.follows = "systems";
        flake-parts.follows = "flake-parts";
        nixpkgs.follows = "nixpkgs";
      };
    };
    pyproject-build-systems = {
      url = "github:pyproject-nix/build-system-pkgs";
      inputs = {
        pyproject-nix.follows = "pyproject-nix";
        uv2nix.follows = "uv2nix";
        nixpkgs.follows = "nixpkgs";
      };
    };

    # Applications
    backupmgr = {
      url = "git+https://git.foxden.network/FoxDen/backupmgr";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    e621dumper = {
      url = "git+https://git.foxden.network/FoxDen/e621dumper";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    fadumper = {
      url = "git+https://git.foxden.network/FoxDen/fadumper";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    foxCaves = {
      url = "git+https://git.foxden.network/foxCaves/foxCaves";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    gitbackup = {
      url = "git+https://git.foxden.network/FoxDen/gitbackup";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
        pyproject-nix.follows = "pyproject-nix";
        uv2nix.follows = "uv2nix";
        pyproject-build-systems.follows = "pyproject-build-systems";
      };
    };
    nvfw-mirror = {
      url = "git+https://git.foxden.network/FoxDen/nvfw-mirror";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
        pyproject-nix.follows = "pyproject-nix";
        uv2nix.follows = "uv2nix";
        pyproject-build-systems.follows = "pyproject-build-systems";
      };
    };
    netcmdr = {
      url = "git+https://git.foxden.network/FoxDen/NetCmdr";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    oauth-jit-radius = {
      url = "git+https://git.foxden.network/FoxDen/oauth-jit-radius";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    superfan = {
      url = "git+https://git.foxden.network/FoxDen/superfan";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    tapemgr = {
      url = "git+https://git.foxden.network/FoxDen/tapemgr";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    uds-proxy = {
      url = "git+https://git.foxden.network/FoxDen/uds-proxy";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    foxIngress = {
      url = "git+https://git.foxden.network/FoxDen/foxIngress";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    foxMail = {
      url = "git+https://git.foxden.network/FoxDen/foxMail";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    foxCast = {
      url = "git+https://git.foxden.network/FoxDen/foxCast";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    plsrdp = {
      url = "git+https://git.foxden.network/FoxDen/plsrdp";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    sheetfox = {
      url = "git+https://git.foxden.network/FoxDen/SheetFox";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };

    spaceage-api = {
      url = "git+https://git.foxden.network/SpaceAge/space_age_api";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    spaceage-starlord = {
      url = "git+https://git.foxden.network/SpaceAge/StarLord";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
        pyproject-nix.follows = "pyproject-nix";
        uv2nix.follows = "uv2nix";
        pyproject-build-systems.follows = "pyproject-build-systems";
      };
    };
    spaceage-tts = {
      url = "git+https://git.foxden.network/SpaceAge/TTS";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
    spaceage-website = {
      url = "git+https://git.foxden.network/SpaceAge/website";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
        pyproject-nix.follows = "pyproject-nix";
        uv2nix.follows = "uv2nix";
        pyproject-build-systems.follows = "pyproject-build-systems";
      };
    };
    darksignsonline = {
      url = "github:Doridian/DarkSignsOnline";
      inputs = {
        nixpkgs.follows = "nixpkgs";
        flake-utils.follows = "flake-utils";
      };
    };
  };

  outputs = inputs: import ./outputs.nix inputs;
}
