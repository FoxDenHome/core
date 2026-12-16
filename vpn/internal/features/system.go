package features

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// System is how features touch the machine, so tests can point them at a
// scratch root and fake commands.
type System struct {
	// Root is prefixed to every absolute path ("" for the real system).
	Root string
	// Run executes a command and returns its combined output.
	Run func(ctx context.Context, name string, args ...string) (string, error)
}

func DefaultSystem() *System {
	return &System{
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			if err != nil {
				return string(out), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return string(out), nil
		},
	}
}

func (s *System) path(p string) string { return filepath.Join(s.Root, p) }

func (s *System) exists(p string) bool {
	_, err := os.Stat(s.path(p))
	return err == nil
}

func (s *System) remove(p string) error {
	err := os.Remove(s.path(p))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (s *System) systemctl(ctx context.Context, args ...string) (string, error) {
	return s.Run(ctx, "systemctl", args...)
}
