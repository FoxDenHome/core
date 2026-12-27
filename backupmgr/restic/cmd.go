package restic

import (
	"errors"
	"log"
	"os/exec"
)

// What restic exits with if it saved a snapshot, but couldn't read some of the files
const exitIncomplete = 3

// Backup doesn't fail for files that couldn't be read: on a running system, some are gone before
// restic gets to them. restic names them in its output.
func (r *Repo) Backup() error {
	err := r.RunWait("backup", "backup")
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == exitIncomplete {
		log.Printf("Warning: saved, but without some files that couldn't be read (see above)")
		return nil
	}
	return err
}

func (r *Repo) Prune() error {
	return r.RunWait("forget", "prune")
}

func (r *Repo) Unlock() error {
	return r.RunWait("unlock", "unlock")
}

func (r *Repo) Mount(target string) error {
	return r.RunWait("mount", "mount", target)
}

func (r *Repo) Exec(cmd string, args ...string) error {
	return r.RunWait(cmd, "exec", args...)
}
