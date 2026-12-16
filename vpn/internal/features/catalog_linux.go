package features

import "path/filepath"

func catalog(stateDir string, sys *System) []Feature {
	return []Feature{newShutdownd(filepath.Join(stateDir, "shutdownd"), sys)}
}
