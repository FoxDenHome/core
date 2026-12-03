{ pkgs, lib, ... }:
let
  python3Packages = pkgs.python3Packages;
in
python3Packages.buildPythonApplication rec {
  pname = "keystone";
  # Unreleased main: v0.1.1 plus AI Port pairing of UniFi cameras without smart
  # detections (seeARMS/keystone#40)
  version = "0.1.1-unstable-2026-12-03";
  pyproject = true;

  src = pkgs.fetchFromGitHub {
    owner = "seeARMS";
    repo = "keystone";
    rev = "fa1f455ffbf00c9046c90f447a10b917f9260b20";
    hash = "sha256-mf/izBc5UWBv1/cQgegCFW/z/ZAEsd1I+OMj7D8KU2U=";
  };

  build-system = [ python3Packages.setuptools ];

  dependencies = with python3Packages; [
    aiohttp
    aiomqtt
    cryptography
    numpy
    onnxruntime
    pillow
    pyyaml
    tokenizers
  ];

  # Keystone shells out to ffmpeg (frame and audio decode) and psql (syncing
  # the password Protect rotates onto the unifi-protect role)
  makeWrapperArgs = [
    "--prefix"
    "PATH"
    ":"
    (lib.makeBinPath [
      pkgs.ffmpeg-headless
      pkgs.postgresql
    ])
  ];

  nativeCheckInputs = with python3Packages; [
    pytestCheckHook
    pytest-asyncio
    pkgs.ffmpeg-headless
  ];

  # These test the Docker entrypoint and installer shell scripts (not packaged
  # here), with a PATH that expects coreutils in /bin
  disabledTestPaths = [
    "tests/test_aio_entrypoint.py"
    "tests/test_setup_scripts.py"
  ];

  pythonImportsCheck = [ "keystone" ];

  meta = {
    description = "Local AI Key and AI Port for UniFi Protect";
    homepage = "https://github.com/seeARMS/keystone";
    license = lib.licenses.asl20;
    mainProgram = "keystone";
  };
}
