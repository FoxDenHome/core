package manager

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/FoxDenHome/core/tapemgr/storage/inventory"
	"github.com/FoxDenHome/core/tapemgr/ui"
	"github.com/FoxDenHome/core/tapemgr/util"
)

func (m *Manager) Backup(targets ...string) error {
	bestFiles := m.inventory.GetBestFiles(m.path)

	for i, target := range targets {
		if err := util.CheckInterrupted(); err != nil {
			return err
		}
		log.Printf("Backing up target %v", target)
		ui.SetTarget("target", target, i+1, len(targets))

		info, err := os.Stat(target)
		if err != nil {
			return err
		}

		handledFiles := make(map[string]bool)

		if !info.IsDir() {
			return m.backupFile(target, handledFiles, bestFiles)
		}

		err = m.backupDir(target, handledFiles, bestFiles)
		if err != nil {
			return err
		}

		err = m.tombstonePath(target, handledFiles, bestFiles)
		if err != nil {
			return err
		}
	}

	return nil
}

func (m *Manager) backupDir(target string, handledFiles map[string]bool, bestFiles map[string]inventory.File) error {
	ui.SetPhase("Scanning")
	ui.SetPath(target)

	entries, err := os.ReadDir(target)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := util.CheckInterrupted(); err != nil {
			return err
		}
		if strings.HasPrefix(entry.Name(), ".") {
			// Dotfiles and dot-directories are never backed up
			continue
		}
		subTarget := filepath.Join(target, entry.Name())
		if entry.IsDir() {
			err = m.backupDir(subTarget, handledFiles, bestFiles)
		} else {
			err = m.backupFile(subTarget, handledFiles, bestFiles)
		}
		if err != nil {
			return err
		}
		// Subdirectories and file writes change these
		ui.SetPhase("Scanning")
		ui.SetPath(target)
	}

	return nil
}

func (m *Manager) tombstonePath(path string, handledFiles map[string]bool, bestFiles map[string]inventory.File) error {
	path = filepath.Clean(path)

	var err error
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path %s is not absolute", path)
	}

	mainPath := m.path.Encrypt(path) + "/"

	newFiles := make([]string, 0)
	for clearRelPath := range bestFiles {
		if handledFiles[clearRelPath] {
			continue
		}
		if !strings.HasPrefix(clearRelPath, mainPath) {
			continue
		}

		if util.Interrupted() {
			break
		}

		log.Printf("[TOMB] /%s", clearRelPath)
		encryptedRelPath := m.path.Encrypt(clearRelPath)

		err = m.loadForSize(TOMBSTONE_SIZE_SPARE)
		if err != nil {
			return err
		}
		ui.SetPhase("Tombstoning")
		ui.FileTombstoned()

		newFiles = append(newFiles, encryptedRelPath)

		if !DryRun {
			tombPath := filepath.Join(m.drive.MountPoint(), encryptedRelPath)
			tombDir := filepath.Dir(tombPath)
			err = os.MkdirAll(tombDir, 0o755)
			if err != nil {
				return err
			}
			err = os.WriteFile(tombPath, []byte{}, 0o644)
			if err != nil {
				return err
			}
		}
	}

	if DryRun || len(newFiles) == 0 {
		return nil
	}

	err = m.currentTape.AddFiles(m.drive, newFiles...)
	m.reportTape()
	if err != nil {
		return err
	}
	return util.CheckInterrupted()
}

func (m *Manager) backupFile(path string, handledFiles map[string]bool, bestFiles map[string]inventory.File) error {
	path = filepath.Clean(path)

	if !filepath.IsAbs(path) {
		return fmt.Errorf("path %s is not absolute", path)
	}

	candidateInfo, err := os.Stat(path)
	if err != nil {
		return err
	}

	encryptedRelPath := m.path.Encrypt(path)

	relPath := util.StripLeadingSlashes(path)
	existingInfo := bestFiles[relPath]

	if handledFiles[relPath] {
		// Same file twice in a backup job
		return nil
	}

	handledFiles[relPath] = true

	if existingInfo != nil && (candidateInfo.ModTime().Sub(existingInfo.GetModifiedTime())) < time.Second {
		// log.Printf("[SKIP] %s", path)
		ui.FileUnchanged()
		return nil
	}

	err = util.CheckInterrupted()
	if err != nil {
		return err
	}

	encryptedPath := filepath.Join(m.drive.MountPoint(), encryptedRelPath)
	log.Printf("[STOR] %s", path)

	err = m.loadForSize(candidateInfo.Size())
	if err != nil {
		return err
	}

	ui.SetPhase("Storing")
	// Abort the copy on interrupt, the partial file is removed below
	progress := util.AbortOnInterrupt(ui.StartFile(path, candidateInfo.Size()))

	if !DryRun {
		err = m.file.EncryptMkdirAll(path, encryptedPath, progress)
		if err != nil {
			ui.EndFile(false)
			_ = os.Remove(encryptedPath)
			_ = m.currentTape.ReloadStats(m.drive)
			m.reportTape()
			return err
		}

		err = m.currentTape.AddFiles(m.drive, encryptedRelPath)
		// Report the new tape usage before the in-flight bytes are dropped
		m.reportTape()
		ui.EndFile(err == nil)
		return err
	}

	ui.EndFile(true)
	return nil
}
