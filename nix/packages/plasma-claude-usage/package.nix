# izll's Claude Usage Plasma widget (org.kde.plasma.claudeusage): Claude Code
# session and weekly limits in the panel (see profiles/workstation/panels.nix).
# Its scripts call curl, script and claude from PATH.
{ pkgs, ... }:
pkgs.stdenvNoCC.mkDerivation (finalAttrs: {
  pname = "plasma-claude-usage";
  version = "2.6.1";

  src = pkgs.fetchFromGitHub {
    owner = "izll";
    repo = "plasma-claude-usage";
    tag = "v${finalAttrs.version}";
    hash = "sha256-cMhf0HFgmE9o0Z5KiQYXHI8KkTwN8e8dr6bloLNpJbs=";
  };

  dontBuild = true;

  installPhase = ''
    runHook preInstall

    dir=$out/share/plasma/plasmoids/org.kde.plasma.claudeusage
    mkdir -p $dir
    cp -r contents metadata.json $dir/
    # notify-send -i claude-usage-widget looks it up in the icon theme
    install -Dm644 contents/icons/claude-usage-widget.svg \
      $out/share/icons/hicolor/scalable/apps/claude-usage-widget.svg

    runHook postInstall
  '';
})
