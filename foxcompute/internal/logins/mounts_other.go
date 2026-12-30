//go:build !darwin

package logins

import "errors"

// Only launchd needs these.
func mounts() ([]mount, error)            { return nil, errors.ErrUnsupported }
func forceUnmount(string) error           { return errors.ErrUnsupported }
func volumeAt(string) (int, int32, error) { return 0, 0, errors.ErrUnsupported }
