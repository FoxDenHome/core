//go:build !linux

package features

// catalog is empty: shutdownd is only built into the Linux daemon.
func catalog(string, *System) []Feature { return nil }
