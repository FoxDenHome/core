# The Home Assistant custom integrations the house uses that nixpkgs doesn't
# have (or has older than what the config entries were made with). HA runs on
# islandfox (foxDen.services.homeassistant), which can't pip-install them at
# runtime, so each one is built here with its Python requirements.
{ pkgs, ... }:
let
  inherit (pkgs) lib fetchFromGitHub;
  py = pkgs.home-assistant.python3Packages;
  inherit (pkgs) buildHomeAssistantComponent;

  libdyson-rest = py.buildPythonPackage rec {
    pname = "libdyson-rest";
    version = "0.17.2";
    pyproject = true;
    src = py.fetchPypi {
      pname = "libdyson_rest";
      inherit version;
      hash = "sha256-/chxl2UbEn14GQZD1Ebtpji3CfkuEDnpbDBwxShXcKc=";
    };
    build-system = [ py.setuptools ];
    dependencies = with py; [
      cryptography
      httpx
      typing-extensions
    ];
    pythonImportsCheck = [ "libdyson_rest" ];
  };

  # tesla_custom pins teslajsonpy==3.15.0, nixpkgs has 3.14.1
  teslajsonpy = py.teslajsonpy.overridePythonAttrs (old: rec {
    version = "3.15.0";
    src = py.fetchPypi {
      pname = "teslajsonpy";
      inherit version;
      hash = "sha256-/p6J9Se2QjsG31TJHPy+XqsfYfaG+baU97BGcapBrtI=";
    };
    doCheck = false;
  });

  # localthings 0.41.0 (what the live entries were made with) wants >=0.1.25
  smartthings-local = py.smartthings-local.overridePythonAttrs (old: rec {
    version = "0.1.27";
    src = fetchFromGitHub {
      owner = "QuiteYellow";
      repo = "SmartThings-Local";
      tag = "v${version}";
      hash = "sha256-QeuRcPWSyWuDlj6NYHYjsGw7CD9vn2BZUmJ01JvxKyY=";
    };
    env = (old.env or { }) // {
      SETUPTOOLS_SCM_PRETEND_VERSION = version;
    };
  });
in
lib.recurseIntoAttrs {
  localthings =
    (pkgs.home-assistant-custom-components.localthings.override {
      inherit smartthings-local;
    }).overrideAttrs
      (old: rec {
        version = "0.41.0";
        src = fetchFromGitHub {
          owner = "mbillow";
          repo = "localthings";
          tag = "v${version}";
          hash = "sha256-PME2iirhA/15EA6quaFzuQxA9cCJKmRxjnu9H5xUfnc=";
        };
        # Its tests trip HA 2026.12's DeviceInfo deprecation check, which only
        # warns at runtime
        doInstallCheck = false;
      });

  vacuula = buildHomeAssistantComponent rec {
    owner = "Snuggert";
    domain = "vacuula";
    version = "0.9.1";
    src = fetchFromGitHub {
      inherit owner;
      repo = "hass-vacuula";
      tag = "v${version}";
      hash = "sha256-TzoiGAFwWSTWZ7sOrCUxEMcGRQx0B+BH3nKPL3AT6oE=";
    };
  };

  tesla_custom = buildHomeAssistantComponent rec {
    owner = "alandtse";
    domain = "tesla_custom";
    version = "3.29.0";
    src = fetchFromGitHub {
      inherit owner;
      repo = "tesla";
      tag = "v${version}";
      hash = "sha256-pwGEws9le3lsD/10V1OJafvru/HbRWbDrl2T2pqSvXI=";
    };
    dependencies = [ teslajsonpy ];
  };

  haghs = buildHomeAssistantComponent rec {
    owner = "HA-Pulse";
    domain = "haghs";
    version = "2.5.0";
    src = fetchFromGitHub {
      inherit owner;
      repo = "home-assistant-global-health-score";
      tag = "v${version}";
      hash = "sha256-0u2wp3W/WUVovk9wls3uRq9hp7cjx/qb8ia9CQnOxTo=";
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
      rev = "362205c8432c03d2a442b9969d2dd3912b8f1520";
      hash = "sha256-Oxe+KqR+CNpsyWOeCnoF3e3kmk1PmRgndz/EP7Dytdo=";
    };
    dependencies = with py; [
      anthropic
      pyserial-asyncio-fast
    ];
  };

  hass_dyson = buildHomeAssistantComponent rec {
    owner = "cmgrayb";
    domain = "hass_dyson";
    version = "0.40.1";
    src = fetchFromGitHub {
      inherit owner;
      repo = "hass-dyson";
      tag = "v${version}";
      hash = "sha256-iu4tMbh5Rpn+51WGtwgI03lUmLi0ns8ftZYgl0N20x4=";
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
      rev = "e46438d3b31ea2206d17a4a6ebfafc0783f112d2";
      hash = "sha256-U1988b/aTh2k6L5/yfzwRhOQcjbSYLA+mDeTlIlApZQ=";
    };
    dependencies = [ py.pyusb ];
  };

  bermuda = buildHomeAssistantComponent rec {
    owner = "agittins";
    domain = "bermuda";
    version = "0.8.7";
    src = fetchFromGitHub {
      inherit owner;
      repo = "bermuda";
      tag = "v${version}";
      hash = "sha256-UY4Cd0yt7yAbsYHr+KsLUan3dJSv80hhEPRmoy+8nO4=";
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
    version = "2.1.2";
    src = fetchFromGitHub {
      inherit owner;
      repo = "hassio-ecoflow";
      tag = "v${version}";
      hash = "sha256-JxMoiGMNeJ2+8wueUGbKnyWljRKN8UJxKQ684Zu7uzc=";
    };
    dependencies = [ py.reactivex ];
  };
}
