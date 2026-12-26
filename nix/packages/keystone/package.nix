{ pkgs, lib, ... }:
let
  python3Packages = pkgs.python3Packages;
in
python3Packages.buildPythonApplication rec {
  pname = "keystone";
  # Renovate bumps this and regenerates src-hash.txt (renovate-local.json)
  # renovate: datasource=github-releases depName=seeARMS/keystone
  version = "0.1.15";
  pyproject = true;

  src = pkgs.fetchFromGitHub {
    owner = "seeARMS";
    repo = "keystone";
    rev = "v${version}";
    hash = lib.trim (builtins.readFile ./src-hash.txt);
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

  doCheck = false;

  pythonImportsCheck = [ "keystone" ];

  meta = {
    description = "Local AI Key and AI Port for UniFi Protect";
    homepage = "https://github.com/seeARMS/keystone";
    license = lib.licenses.asl20;
    mainProgram = "keystone";
  };
}
