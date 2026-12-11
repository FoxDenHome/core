{ pkgs, lib, ... }:
let
  python3Packages = pkgs.python3Packages;
in
python3Packages.buildPythonApplication rec {
  pname = "keystone";
  # Renovate bumps this and regenerates src-hash.txt (renovate-local.json)
  # renovate: datasource=github-releases depName=seeARMS/keystone
  version = "0.1.14";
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
    # Races: it reads last_error as soon as avc_incompatible is set, before the
    # relay loop has stored the error that goes with it
    "tests/test_aiport.py::test_flv_relay_reencodes_h265_with_vaapi[vaapi-device-unavailable]"
  ];
  # Same for these, which run the Docker Postgres entrypoints (they need bash
  # and `python -m keystone` resolvable from the source tree)
  disabledTests = [
    "test_docker_trusted_peer_rules"
    "test_postgres_entrypoint_passes_server_args_after_validation"
    "test_docker_rejects_invalid_trusted_peers_before_writing"
    "test_aio_entrypoint_reads_trusted_peers_from_config_yaml_and_env_overrides"
    # These start `python -I -m keystone.pg_forward`, and -I drops the
    # PYTHONPATH the check phase finds keystone through
    "test_invalid_config_cli"
    "test_cli_signals_close_both_ends"
    # This sets PYTHONPATH to keystone's own site-packages alone, which drops
    # its dependencies (pyyaml)
    "test_cli_reports_yaml_warning_at_configured_log_level"
    # Races: it measures the camera clock offset against the real event loop
    # clock around each pull, so a slow round trip on a loaded builder moves the
    # stamps past its 5 ms tolerance
    "test_camera_clock_and_lease_from_pull"
  ];

  pythonImportsCheck = [ "keystone" ];

  meta = {
    description = "Local AI Key and AI Port for UniFi Protect";
    homepage = "https://github.com/seeARMS/keystone";
    license = lib.licenses.asl20;
    mainProgram = "keystone";
  };
}
