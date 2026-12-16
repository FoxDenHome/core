package restic

func (r *Repo) Backup() error {
	return r.RunWait("backup", "backup")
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
