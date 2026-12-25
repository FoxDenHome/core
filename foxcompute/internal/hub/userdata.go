package hub

import (
	_ "embed"
	"strings"
)

//go:embed userdata.sh
var userDataScript string

//go:embed install.sh
var installScriptTemplate string

//go:embed install-macos.sh
var installMacTemplate string

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// userData is the script a rented server runs on its first boot.
func userData(hub, token string, keys []string) string {
	return strings.NewReplacer(
		"@HUB@", shellQuote(hub),
		"@TOKEN@", shellQuote(token),
		"@KEYS@", shellQuote(strings.Join(keys, "\n")),
	).Replace(userDataScript)
}

// installMac puts the agent on a Mac, where install.sh runs it.
func installMac(hub string) string {
	return strings.NewReplacer("@HUB@", shellQuote(hub)).Replace(installMacTemplate)
}

// installScript puts the agent on a machine that doesn't run NixOS, with Nix and
// the logins for claims.
func installScript(hub string, nix Nix) string {
	installer, nixpkgs := "https://nixos.org/nix/install", "github:NixOS/nixpkgs/nixos-unstable"
	if nix.Version != "" {
		installer = "https://releases.nixos.org/nix/nix-" + nix.Version + "/install"
	}
	if nix.Nixpkgs != "" {
		nixpkgs = "github:NixOS/nixpkgs/" + nix.Nixpkgs
	}
	return strings.NewReplacer(
		"@HUB@", shellQuote(hub),
		"@NIX_INSTALLER@", shellQuote(installer),
		"@NIXPKGS@", shellQuote(nixpkgs),
	).Replace(installScriptTemplate)
}
