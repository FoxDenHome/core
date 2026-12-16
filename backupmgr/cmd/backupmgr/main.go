package main

import (
	"flag"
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

	switch *cmdMode {
	case "backup":
		forTargetRepo(*autoUnlock, true, *targetRepo, config, func(name string, repo *restic.Repo) {
			log.Printf("Backing up repo %s", name)
			err := repo.Backup()
			if err != nil {
				log.Printf("Failed to back up repo %s: %v", name, err)
			}
		})
	case "prune":
		forTargetRepo(*autoUnlock, true, *targetRepo, config, func(name string, repo *restic.Repo) {
			log.Printf("Pruning repo %s", name)
			err := repo.Prune()
			if err != nil {
				log.Printf("Failed to prune repo %s: %v", name, err)
			}
		})
	case "mount":
		forTargetRepo(*autoUnlock, false, *targetRepo, config, func(name string, repo *restic.Repo) {
			log.Printf("Mounting repo %s", name)
			err := repo.Mount(flag.Arg(0))
			if err != nil {
				log.Printf("Failed to mount repo %s: %v", name, err)
			}
		})
	case "exec":
		forTargetRepo(*autoUnlock, *execMulti, *targetRepo, config, func(name string, repo *restic.Repo) {
			log.Printf("Executing command in repo %s", name)
			err := repo.Exec(flag.Arg(0), flag.Args()[1:]...)
			if err != nil {
				log.Printf("Failed to execute command in repo %s: %v", name, err)
			}
		})
	case "help":
		flag.Usage()
		return
	default:
		log.Fatalf("Unknown mode: %s", *cmdMode)
	}

	log.Printf("All done!")
}

func forTargetRepo(autoUnlock bool, allowMulti bool, target string, config *restic.Config, fnRaw func(name string, repo *restic.Repo)) {
	fnWrapped := fnRaw
	if autoUnlock {
		fnWrapped = func(name string, repo *restic.Repo) {
			log.Printf("Removing stale locks from repo %s", name)
			if err := repo.Unlock(); err != nil {
				log.Printf("Failed to remove stale locks for repo %s: %v", name, err)
			}
			fnRaw(name, repo)
		}
	}

	if target == "*" {
		for name, repo := range config.Repos {
			fnWrapped(name, repo)
			if !allowMulti {
				break
			}
		}
	} else {
		repo, ok := config.Repos[target]
		if !ok {
			log.Fatalf("No such repo: %s", target)
		}
		fnWrapped(target, repo)
	}
}
