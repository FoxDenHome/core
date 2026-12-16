package main

import (
	"encoding/base64"
	"flag"
	"log"
	"os"
	"strings"

	"github.com/FoxDenHome/core/tapemgr/scsi/drive"
	"github.com/FoxDenHome/core/tapemgr/scsi/loader"
	"github.com/FoxDenHome/core/tapemgr/storage/encryption"
	"github.com/FoxDenHome/core/tapemgr/storage/inventory"
	"github.com/FoxDenHome/core/tapemgr/storage/manager"
	"github.com/FoxDenHome/core/tapemgr/ui"
	"github.com/FoxDenHome/core/tapemgr/util"
)

var fileManager *manager.Manager

func main() {
	log.Printf("tapemgr (git %s) starting up", util.GetGitRev())
	util.HandleInterrupts()

	configFile := os.Getenv("TAPEMGR_CONFIG")
	if configFile == "" {
		configFile = "/etc/tapemgr/config.json"
	}
	config, err := loadConfig(configFile)
	if err != nil {
		log.Fatalf("Failed to load config %s: %v", configFile, err)
	}

	loaderDeviceStr := flag.String("loader-device", config.LoaderDevice, "Path to the SCSI tape loader device")
	driveDeviceStr := flag.String("drive-device", config.DriveDevice, "Path to the SCSI tape drive device")
	tapeMount := flag.String("tape-mount", config.TapeMount, "Path to the tape mount point")
	tapesPath := flag.String("tapes-path", config.TapesPath, "Path to the tapes directory")
	cmdMode := flag.String("mode", "help", "Mode to run in (scan, statistics, backup, restore-tape, restore-file, mount, format)")
	dryRun := flag.Bool("dry-run", config.DryRun, "Dry run mode (do not perform any write operations)")
	flag.Parse()
	manager.DryRun = *dryRun

	fileCryptor, err := encryption.NewFileCryptor(config.TapeFileKey, config.TapeFileOldKeys)
	if err != nil {
		log.Fatalf("Failed to create file cryptor: %v", err)
	}
	if !fileCryptor.IsPostQuantum() {
		log.Printf("WARNING: tape-file-key is not a post-quantum key; generate one with age-keygen -pq and move the current key to tape-file-old-keys")
	}

	b64decoded, err := base64.StdEncoding.DecodeString(config.TapePathKey)
	if err != nil {
		log.Fatalf("Failed to base64 decode tape path key: %v", err)
	}

	nameCryptor, err := encryption.NewPathCryptor(b64decoded)
	if err != nil {
		log.Fatalf("Failed to create path cryptor: %v", err)
	}

	loaderDevice, err := loader.NewTapeLoader(*loaderDeviceStr)
	if err != nil {
		log.Fatalf("Failed to create tape loader: %v", err)
	}

	driveDevice, err := drive.NewTapeDrive(*driveDeviceStr, *tapeMount)
	if err != nil {
		log.Fatalf("Failed to create tape drive: %v", err)
	}

	log.Printf("Loading tape inventory...")

	inv, err := inventory.New(*tapesPath)
	if err != nil {
		log.Fatalf("Failed to create inventory: %v", err)
	}

	log.Printf("Loaded %d tapes from inventory", inv.TapeCount())

	fileManager, err = manager.New(fileCryptor, nameCryptor, inv, loaderDevice, driveDevice)
	if err != nil {
		log.Fatalf("Failed to create manager: %v", err)
	}

	log.Printf("tapemgr startup done, parsing command")

	switch strings.ToLower(*cmdMode) {
	case "scan":
		defer putLibraryToIdle()

		barcode := flag.Arg(0)
		if barcode == "" {
			log.Fatalf("No barcode provided for scan")
		}

		err := fileManager.ScanTape(barcode)
		if err != nil {
			failf("Failed to scan tape %s: %v", barcode, err)
		}

	case "statistics":
		for _, tape := range inv.GetTapesSortByFreeDesc() {
			free := tape.GetFree()
			size := tape.GetSize()

			fileCount := len(tape.GetFiles())

			log.Printf(
				"Tape: %s, Size: %s (%s free, %d%% used by %d %s)",
				tape.GetBarcode(),
				util.FormatSize(size),
				util.FormatSize(free),
				(100*(size-free))/size,
				fileCount,
				util.PluralizeS("file", fileCount),
			)
		}

	case "backup":
		ui.Start(ui.ModeBackup)
		// Deferred first so the status stays up while the tape is unloaded
		defer ui.Stop()
		defer putLibraryToIdle()

		err = fileManager.Backup(config.Targets...)
		if err != nil {
			failf("Failed to backup: %v", err)
		}
		log.Printf("Backup done: %s", ui.Summary())

	case "mount":
		defer putLibraryToIdle()

		barcode := flag.Arg(0)
		if barcode == "" {
			log.Fatalf("No barcode provided for scan")
		}

		err := fileManager.MountTapeWait(barcode)
		if err != nil {
			failf("Failed to mount tape %s: %v", barcode, err)
		}

	case "format":
		defer putLibraryToIdle()

		barcode := flag.Arg(0)
		if barcode == "" {
			log.Fatalf("No barcode provided for format")
		}

		err := fileManager.FormatTape(barcode)
		if err != nil {
			failf("Failed to format tape %s: %v", barcode, err)
		}

	case "restore-tape":
		ui.Start(ui.ModeRestore)
		defer ui.Stop()
		defer putLibraryToIdle()

		target := flag.Arg(0)
		tapes := flag.Args()[1:]
		tapesMap := make(map[string]bool)
		for _, tape := range tapes {
			tapesMap[tape] = true
		}

		err := fileManager.Restore(func(path string, info inventory.File) bool {
			return tapesMap[info.GetTape().GetBarcode()]
		}, target)
		if err != nil {
			failf("Failed to restore tapes: %v", err)
		}
		log.Printf("Restore done: %s", ui.Summary())

	case "restore-file":
		ui.Start(ui.ModeRestore)
		defer ui.Stop()
		defer putLibraryToIdle()

		target := flag.Arg(0)

		files := flag.Args()[1:]
		for i, file := range files {
			files[i] = strings.Trim(file, "/")
		}

		err := fileManager.Restore(func(path string, info inventory.File) bool {
			for _, file := range files {
				if file == path {
					return true
				}
				if strings.HasPrefix(path, file+"/") {
					return true
				}
			}
			return false
		}, target)
		if err != nil {
			failf("Failed to restore files: %v", err)
		}
		log.Printf("Restore done: %s", ui.Summary())

	case "help":
		flag.Usage()
		return
	default:
		log.Printf("Unknown mode: %v", *cmdMode)
		flag.Usage()
		return
	}

	log.Printf("tapemgr command done, shutting down")
}

// failf unmounts and unloads the tape before exiting, as log.Fatalf skips deferred calls
func failf(format string, v ...any) {
	putLibraryToIdle()
	ui.Stop()
	log.Fatalf(format, v...)
}

func putLibraryToIdle() {
	err := fileManager.UnmountAndUnload()
	if err != nil {
		log.Printf("Error unmounting and unloading tape: %v", err)
	}
}
