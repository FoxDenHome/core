{ pkgs, lib, ... }:
let
  python3Packages = pkgs.python3Packages;
in
python3Packages.buildPythonApplication rec {
  pname = "keystone";
  version = "0.1.1";
  pyproject = true;

  src = pkgs.fetchFromGitHub {
    owner = "seeARMS";
    repo = "keystone";
    rev = "v${version}";
    hash = "sha256-wwFCYpn/GD1B6EQWnWKKTE41wP14MT0jQr4p5l3SZl4=";
  };

  patches = [
    # Logs (redacted) UiStreamControl and unhandled AI Port RPC payloads, and tries
    # UiStreamControl (pairing a non-AI UniFi camera) through the ONVIF pairing path
    ./uistreamcontrol.patch
  ];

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

  pythonImportsCheck = [ "keystone" ];

  meta = {
    description = "Local AI Key and AI Port for UniFi Protect";
    homepage = "https://github.com/seeARMS/keystone";
    license = lib.licenses.asl20;
    mainProgram = "keystone";
  };
}
