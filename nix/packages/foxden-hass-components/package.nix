# The Home Assistant custom integrations the house uses that nixpkgs doesn't
# have (or has older than what the config entries were made with). HA runs on
# islandfox (foxDen.services.homeassistant), which can't pip-install them at
# runtime, so each one is built here with its Python requirements.
#
# Renovate bumps every version (or rev) that follows a '# renovate:' comment
# and regenerates the source's hash in hashes/<key>.txt, where <key> is its
# depName as Renovate sanitizes it (lowercase, '/' -> '-'), which srcs.<key>
# below builds (renovate-local.json). A new source gets the same: comment,
# hash file and srcs entry.
{ pkgs, ... }:
let
  inherit (pkgs) lib fetchFromGitHub;
  py = pkgs.home-assistant.python3Packages;
  inherit (pkgs) buildHomeAssistantComponent;

  hashOf = key: lib.trim (builtins.readFile ./hashes/${key}.txt);

  # Not bumped by Renovate: it has to be exactly what hass_dyson's manifest.json
  # pins, so it moves by hand when a hass_dyson bump fails to build.
  libdyson-rest = py.buildPythonPackage rec {
    pname = "libdyson-rest";
    version = "0.18.0";
    pyproject = true;
    src = py.fetchPypi {
      pname = "libdyson_rest";
      inherit version;
      hash = "sha256-5iZxP/Id22ZtoXVqJq+dJaKwEu5g+n+WWrWknu6ZBeg=";
    };
    build-system = [ py.setuptools ];
    dependencies = with py; [
      cryptography
      httpx
      typing-extensions
    ];
    pythonImportsCheck = [ "libdyson_rest" ];
  };

  # tesla_custom pins teslajsonpy==3.15.3, nixpkgs has 3.14.1. Not bumped by
  # Renovate: it has to be exactly what tesla_custom's manifest.json pins, so
  # it moves by hand when a tesla_custom bump fails to build.
  teslajsonpy = py.teslajsonpy.overridePythonAttrs (old: rec {
    version = "3.15.3";
    src = py.fetchPypi {
      pname = "teslajsonpy";
      inherit version;
      hash = "sha256-tijcQfJZ2zaJdq3tyaj75lH/rNMBhpT9qjMjjskjO+8=";
    };
    doCheck = false;
  });

  # localthings 0.41.0 (what the live entries were made with) wants >=0.1.25
  smartthings-local = py.smartthings-local.overridePythonAttrs (old: rec {
    # renovate: datasource=github-tags depName=QuiteYellow/SmartThings-Local versioning=pep440
    version = "0.1.31";
    src = fetchFromGitHub {
      owner = "QuiteYellow";
      repo = "SmartThings-Local";
      tag = "v${version}";
      hash = hashOf "quiteyellow-smartthings-local";
    };
    # The scripts its tests write and run start with it, and the sandbox has no /usr/bin/env
    postPatch = (old.postPatch or "") + ''
      substituteInPlace tests/test_push_env.py \
        --replace-fail '/usr/bin/env bash' '${pkgs.runtimeShell}'
    '';
    env = (old.env or { }) // {
      SETUPTOOLS_SCM_PRETEND_VERSION = version;
    };
  });
in
let
  components = {
    localthings =
      (pkgs.home-assistant-custom-components.localthings.override {
        inherit smartthings-local;
      }).overrideAttrs
        (old: rec {
          # renovate: datasource=github-tags depName=mbillow/localthings versioning=pep440
          version = "0.45.0";
          src = fetchFromGitHub {
            owner = "mbillow";
            repo = "localthings";
            tag = "v${version}";
            hash = hashOf "mbillow-localthings";
          };
          # nixpkgs' only patch fixes 0.41.0's tests, and no longer applies
          patches = [ ];
          # Its tests trip HA 2026.12's DeviceInfo deprecation check, which only
          # warns at runtime
          doInstallCheck = false;
        });

    vacuula = buildHomeAssistantComponent rec {
      owner = "Snuggert";
      domain = "vacuula";
      # renovate: datasource=github-tags depName=Snuggert/hass-vacuula versioning=pep440
      version = "0.9.1";
      src = fetchFromGitHub {
        inherit owner;
        repo = "hass-vacuula";
        tag = "v${version}";
        hash = hashOf "snuggert-hass-vacuula";
      };
    };

    tesla_custom = buildHomeAssistantComponent rec {
      owner = "alandtse";
      domain = "tesla_custom";
      # renovate: datasource=github-tags depName=alandtse/tesla versioning=pep440
      version = "3.31.1";
      src = fetchFromGitHub {
        inherit owner;
        repo = "tesla";
        tag = "v${version}";
        hash = hashOf "alandtse-tesla";
      };
      dependencies = [ teslajsonpy ];
    };

    haghs = buildHomeAssistantComponent rec {
      owner = "HA-Pulse";
      domain = "haghs";
      # renovate: datasource=github-tags depName=HA-Pulse/home-assistant-global-health-score versioning=pep440
      version = "2.6.1";
      src = fetchFromGitHub {
        inherit owner;
        repo = "home-assistant-global-health-score";
        tag = "v${version}";
        hash = hashOf "ha-pulse-home-assistant-global-health-score";
      };
      dependencies = [ py.psutil ];
    };

    cc1101duino = buildHomeAssistantComponent {
      owner = "FoxDenHome";
      domain = "cc1101duino";
      version = "2.5.1";
      src = fetchFromGitHub {
        owner = "FoxDenHome";
        repo = "CC1101Duino";
        # renovate: datasource=git-refs depName=FoxDenHome/CC1101Duino packageName=https://github.com/FoxDenHome/CC1101Duino branch=main
        rev = "362205c8432c03d2a442b9969d2dd3912b8f1520";
        hash = hashOf "foxdenhome-cc1101duino";
      };
      dependencies = with py; [
        anthropic
        pyserial-asyncio-fast
      ];
    };

    hass_dyson = buildHomeAssistantComponent rec {
      owner = "cmgrayb";
      domain = "hass_dyson";
      # renovate: datasource=github-tags depName=cmgrayb/hass-dyson versioning=pep440
      version = "0.41.0";
      src = fetchFromGitHub {
        inherit owner;
        repo = "hass-dyson";
        tag = "v${version}";
        hash = hashOf "cmgrayb-hass-dyson";
      };
      # Its Makefile sets up a dev venv
      dontBuild = true;
      dependencies = [
        libdyson-rest
        py.paho-mqtt
      ];
    };

    sndway_spl = buildHomeAssistantComponent {
      owner = "FoxDenHome";
      domain = "sndway_spl";
      version = "0.1.0";
      src = fetchFromGitHub {
        owner = "FoxDenHome";
        repo = "hass-sndway-sw525b";
        # renovate: datasource=git-refs depName=FoxDenHome/hass-sndway-sw525b packageName=https://github.com/FoxDenHome/hass-sndway-sw525b branch=main
        rev = "e46438d3b31ea2206d17a4a6ebfafc0783f112d2";
        hash = hashOf "foxdenhome-hass-sndway-sw525b";
      };
      dependencies = [ py.pyusb ];
    };

    bermuda = buildHomeAssistantComponent rec {
      owner = "agittins";
      domain = "bermuda";
      # renovate: datasource=github-tags depName=agittins/bermuda versioning=pep440
      version = "0.8.7";
      src = fetchFromGitHub {
        inherit owner;
        repo = "bermuda";
        tag = "v${version}";
        hash = hashOf "agittins-bermuda";
      };
      # The release workflow stamps the version, the tag has 0.0.0
      postPatch = ''
        substituteInPlace custom_components/bermuda/manifest.json \
          --replace-fail '"version": "0.0.0"' '"version": "${version}"'
      '';
    };

    ecoflow = buildHomeAssistantComponent rec {
      owner = "klevytskyi";
      domain = "ecoflow";
      # renovate: datasource=github-tags depName=klevytskyi/hassio-ecoflow versioning=pep440
      version = "2.1.3";
      src = fetchFromGitHub {
        inherit owner;
        repo = "hassio-ecoflow";
        tag = "v${version}";
        hash = hashOf "klevytskyi-hassio-ecoflow";
      };
      dependencies = [ py.reactivex ];
    };
  };
in
lib.recurseIntoAttrs components
// {
  # Everything above in one, for CI (.forgejo/workflows/hass-components.yml)
  all = pkgs.linkFarmFromDrvs "foxden-hass-components" (lib.attrValues components);

  # What Renovate's hash regeneration builds, by the key of hashes/<key>.txt
  srcs = {
    quiteyellow-smartthings-local = smartthings-local.src;
    mbillow-localthings = components.localthings.src;
    snuggert-hass-vacuula = components.vacuula.src;
    alandtse-tesla = components.tesla_custom.src;
    ha-pulse-home-assistant-global-health-score = components.haghs.src;
    foxdenhome-cc1101duino = components.cc1101duino.src;
    cmgrayb-hass-dyson = components.hass_dyson.src;
    foxdenhome-hass-sndway-sw525b = components.sndway_spl.src;
    agittins-bermuda = components.bermuda.src;
    klevytskyi-hassio-ecoflow = components.ecoflow.src;
  };
}
