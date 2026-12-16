package scsi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func boolToFlag(val bool, pos uint8) uint8 {
	if val {
		return 1 << pos
	}
	return 0
}

func flagToBool(flag uint8, pos uint8) bool {
	return (flag & (1 << pos)) != 0
}

func GetDeviceNames(devicePath string, classDir string) (classDevices []string, genericDev string, err error) {
	var realDevicePath string
	// Path can be a symlink to either /dev/sg (then we will look up direct)
	// or non-sg like /dev/sch0 or /dev/nst0 (then we will look up generic first)
	realDevicePath, err = filepath.EvalSymlinks(devicePath)
	if err != nil {
		return
	}

	devName := strings.TrimPrefix(realDevicePath, "/dev/")
	if strings.Contains(devName, "/") {
		err = fmt.Errorf("did not end up at /dev/filename for %s (%s)", realDevicePath, devName)
		return
	}

	if strings.HasPrefix(devName, "sg") { // e.g. sg0
		genericDev = devName
	} else {
		var linkDest string
		linkDest, err = os.Readlink(fmt.Sprintf("/sys/class/%s/%s/device/generic", classDir, devName))
		if err != nil {
			return
		}
		genericDev = filepath.Base(linkDest)
	}

	var dirEnts []os.DirEntry
	dirEnts, err = os.ReadDir(fmt.Sprintf("/sys/class/scsi_generic/%s/device/%s/", genericDev, classDir))
	if err != nil {
		return
	}

	classDevices = make([]string, 0, len(dirEnts))
	for _, dirEnt := range dirEnts {
		classDevices = append(classDevices, dirEnt.Name())
	}

	return
}
