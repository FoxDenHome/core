package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/FoxDenHome/core/backupmgr/restic"
	"github.com/FoxDenHome/core/backupmgr/util"
)

func main() {
	log.Printf("backupmgr revision %s", util.GetGitRev())

	configFile := os.Getenv("BACKUPMGR_CONFIG")
	if configFile == "" {
		configFile = "/etc/backupmgr/config.json"
	}

	config, err := restic.LoadConfig(configFile)
	if err != nil {
		log.Fatalf("Failed to load config %s: %v", configFile, err)
	}

	targetRepo := flag.String("repo", "*", "Name of the repository to use (* for all)")
	cmdMode := flag.String("mode", "help", "Mode to run in (backup, mount, prune, help)")
	execMulti := flag.Bool("exec-multi", false, "Run \"exec\" on multiple/all repositories, not first match")
	autoUnlock := flag.Bool("auto-unlock", false, "Automatically remove stale locks prior to the operation")
	flag.Parse()

	ok := true
	switch *cmdMode {
	case "backup":
		ok = forTargetRepo(*autoUnlock, true, *targetRepo, config, func(name string, repo *restic.Repo) error {
			log.Printf("Backing up repo %s", name)
			if err := repo.Backup(); err != nil {
				return fmt.Errorf("failed to back up repo %s: %w", name, err)
			}
			return nil
		})
	case "prune":
		ok = forTargetRepo(*autoUnlock, true, *targetRepo, config, func(name string, repo *restic.Repo) error {
			log.Printf("Pruning repo %s", name)
			if err := repo.Prune(); err != nil {
				return fmt.Errorf("failed to prune repo %s: %w", name, err)
			}
			return nil
		})
	case "mount":
		ok = forTargetRepo(*autoUnlock, false, *targetRepo, config, func(name string, repo *restic.Repo) error {
			log.Printf("Mounting repo %s", name)
			if err := repo.Mount(flag.Arg(0)); err != nil {
				return fmt.Errorf("failed to mount repo %s: %w", name, err)
			}
			return nil
		})
	case "exec":
		ok = forTargetRepo(*autoUnlock, *execMulti, *targetRepo, config, func(name string, repo *restic.Repo) error {
			log.Printf("Executing command in repo %s", name)
			if err := repo.Exec(flag.Arg(0), flag.Args()[1:]...); err != nil {
				return fmt.Errorf("failed to execute command in repo %s: %w", name, err)
			}
			return nil
		})
	case "help":
		flag.Usage()
		return
	default:
		log.Fatalf("Unknown mode: %s", *cmdMode)
	}

	if !ok {
		log.Fatalf("Done, with failures (see above)")
	}
	log.Printf("All done!")
}

// forTargetRepo returns whether it worked for all of them. One that fails doesn't keep the others from their turn.
func forTargetRepo(autoUnlock bool, allowMulti bool, target string, config *restic.Config, fn func(name string, repo *restic.Repo) error) bool {
	run := func(name string, repo *restic.Repo) bool {
		if autoUnlock {
			log.Printf("Removing stale locks from repo %s", name)
			if err := repo.Unlock(); err != nil {
				// If that matters, what comes next fails, too
				log.Printf("Failed to remove stale locks for repo %s: %v", name, err)
			}
		}
		if err := fn(name, repo); err != nil {
			log.Printf("Error: %v", err)
			return false
		}
		return true
	}

	if target != "*" {
		repo, ok := config.Repos[target]
		if !ok {
			log.Fatalf("No such repo: %s", target)
		}
		return run(target, repo)
	}

	ok := true
	for name, repo := range config.Repos {
		ok = run(name, repo) && ok
		if !allowMulti {
			break
		}
	}
	return ok
}
