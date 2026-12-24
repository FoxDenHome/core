package hub

import (
	_ "embed"
	"strings"
)

//go:embed userdata.sh
var userDataScript string

// userData is the script a rented server runs on its first boot.
func userData(hub, token string, keys []string) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return strings.NewReplacer(
		"@HUB@", quote(hub),
		"@TOKEN@", quote(token),
		"@KEYS@", quote(strings.Join(keys, "\n")),
	).Replace(userDataScript)
}
