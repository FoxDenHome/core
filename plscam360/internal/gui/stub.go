//go:build nogui

package gui

import (
	"context"
	"errors"
)

// Run reports that this build has no tray app.
func Run(context.Context) error {
	return errors.New("built without the tray app (-tags nogui)")
}
