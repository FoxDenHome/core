{ lib, pkgs, ... }:
let
  version = "0.1.0-unstable-2026-11-09";

  src = pkgs.applyPatches {
    name = "anisette-on-wine-source";
    src = pkgs.fetchFromGitHub {
      owner = "Sank6";
      repo = "Anisette-on-Wine";
      rev = "cfb858ce36e6c6a17e7230c89146deb4ff71a417";
      hash = "sha256-VHTTtEdH6gXlV1kQUxyFx75TXWKN7mLbVYOlruLLqxw=";
    };
    patches = [
      # Run the v3 SPIM/CPIM handshake for clients instead of skipping to
      # ProvisioningSuccess (SideStore requires it), and serve
      # /v3/sidestore_config with this machine's identity for SideStore
      ./client-provisioning.patch
    ];
  };

  wine = pkgs.wineWow64Packages.stable;

  # Windows program that loads iCloud's CoreADI64 through AOSKit under Wine
  helper = pkgs.pkgsCross.mingw-msvcrt-x86_64.stdenv.mkDerivation {
    pname = "anisette-on-wine-helper";
    inherit version src;
    sourceRoot = "${src.name}/harness";

    nativeBuildInputs = [ pkgs.cmake ];

    installPhase = ''
      runHook preInstall
      install -Dm644 anisette-helper.exe -t $out/bin
      runHook postInstall
    '';
  };

  # fe3.delivery.mp.microsoft.com chains to it, see fetch-icloud.py
  microsoftRoot2011 = pkgs.runCommand "microsoft-root-ca-2011.pem" {
    nativeBuildInputs = [ pkgs.openssl ];
    src = pkgs.fetchurl {
      url = "http://www.microsoft.com/pki/certs/MicRooCerAut2011_2011_03_22.crt";
      sha256 = "0qbwxl3phyp814dskl31nl10lciplvwr7svjzhkkz54phjkzczc4";
    };
  } "openssl x509 -inform der -in $src -out $out";
in
pkgs.python3Packages.buildPythonApplication {
  pname = "anisette-on-wine";
  inherit version src;
  pyproject = true;

  build-system = [ pkgs.python3Packages.setuptools ];

  postInstall = ''
    install -Dm755 ${./fetch-icloud.py} $out/bin/anisette-icloud-fetch
  '';

  makeWrapperArgs = [
    "--prefix"
    "PATH"
    ":"
    "${wine}/bin"
    "--set-default"
    "FE3_CA_FILE"
    "${microsoftRoot2011}"
  ];

  passthru = { inherit helper wine; };

  meta = {
    description = "Anisette v3 server backed by the Windows iCloud ADI libraries under Wine";
    homepage = "https://github.com/Sank6/Anisette-on-Wine";
    platforms = [ "x86_64-linux" ];
    mainProgram = "anisette-on-wine";
  };
}
