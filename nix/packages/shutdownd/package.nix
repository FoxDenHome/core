# Shuts the machine down on request from HomeAssistant (mTLS)
{
  lib,
  pkgs,
  ...
}:
let
  rev = "cf86edff08948bedab81cf98185a547f0fbd718b";
in
pkgs.buildGoModule {
  pname = "shutdownd";
  version = "0-unstable-2026-11-10";

  src = pkgs.fetchFromGitHub {
    owner = "FoxDenHome";
    repo = "shutdownd";
    inherit rev;
    hash = "sha256-M/un7ylZMth35PEhuxZ3CsumLMbWgaDo8B8HoIZLYYE=";
  };

  vendorHash = "sha256-r8rb6XEJ7YYTcyBB6xvdAyKA0KpWsyRwdaN678qVxLw=";

  # It starts and stops shutdownd-run.service with a hardcoded systemctl path
  postPatch = ''
    substituteInPlace listener/http_other.go \
      --replace-fail /usr/bin/systemctl ${pkgs.systemd}/bin/systemctl
  '';

  subPackages = [ "cmd/shutdownd" ];
  ldflags = [
    "-s"
    "-w"
    "-X github.com/FoxDenHome/shutdownd/util.commit=${rev}"
  ];

  meta = {
    description = "Shut down on request from HomeAssistant (mTLS)";
    homepage = "https://github.com/FoxDenHome/shutdownd";
    platforms = lib.platforms.linux;
    mainProgram = "shutdownd";
  };
}
