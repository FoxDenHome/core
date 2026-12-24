package hub

import (
	_ "embed"
	"strings"
)

//go:embed userdata.sh
var userDataScript string

//go:embed install.sh
var installScriptTemplate string

// limitsScript installs foxcompute-run, for machines that make no logins.
//
//go:embed limits.sh
var limitsScript string

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// userData is the script a rented server runs on its first boot.
func userData(hub, token string, keys []string) string {
	return strings.NewReplacer(
		"@HUB@", shellQuote(hub),
		"@TOKEN@", shellQuote(token),
		"@KEYS@", shellQuote(strings.Join(keys, "\n")),
		"@LIMITS@\n", limitsScript,
	).Replace(userDataScript)
}

// installScript puts the agent on a machine of ours that doesn't run NixOS.
func installScript(hub string) string {
	return strings.NewReplacer(
		"@HUB@", shellQuote(hub),
		"@LIMITS@\n", limitsScript,
	).Replace(installScriptTemplate)
}
