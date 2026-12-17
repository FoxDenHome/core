package uvc

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// USB descriptor constants for finding extension units.
const (
	usbDTInterface     = 0x04
	usbClassVideo      = 0x0e
	usbSubclassControl = 0x01
	uvcCSInterface     = 0x24
	uvcVCExtensionUnit = 0x06
)

// GUID is an extension unit's guidExtensionCode, as the 16 bytes in the
// descriptor (the first three groups little-endian, Microsoft style).
type GUID [16]byte

// ParseGUID parses "XXXXXXXX-XXXX-XXXX-XXXX-XXXXXXXXXXXX".
func ParseGUID(s string) (GUID, error) {
	var g GUID
	h := strings.ReplaceAll(s, "-", "")
	if len(h) != 32 {
		return g, fmt.Errorf("uvc: bad GUID %q", s)
	}
	var raw [16]byte
	for i := range raw {
		v, err := strconv.ParseUint(h[2*i:2*i+2], 16, 8)
		if err != nil {
			return g, fmt.Errorf("uvc: bad GUID %q", s)
		}
		raw[i] = byte(v)
	}
	// Data1 (4 bytes), Data2, Data3 (2 each) are stored little-endian.
	g[0], g[1], g[2], g[3] = raw[3], raw[2], raw[1], raw[0]
	g[4], g[5] = raw[5], raw[4]
	g[6], g[7] = raw[7], raw[6]
	copy(g[8:], raw[8:])
	return g, nil
}

// MustGUID is ParseGUID for constants.
func MustGUID(s string) GUID {
	g, err := ParseGUID(s)
	if err != nil {
		panic(err)
	}
	return g
}

func (g GUID) String() string {
	return fmt.Sprintf("%02X%02X%02X%02X-%02X%02X-%02X%02X-%X-%X",
		g[3], g[2], g[1], g[0], g[5], g[4], g[7], g[6], g[8:10], g[10:])
}

// ExtensionUnits parses a USB configuration descriptor blob (sysfs
// "descriptors") and returns the unit IDs of the VideoControl interface's
// extension units by GUID.
func ExtensionUnits(descs []byte) map[GUID]uint8 {
	units := map[GUID]uint8{}
	inVC := false
	for i := 0; i+2 <= len(descs); {
		n, typ := int(descs[i]), descs[i+1]
		if n < 2 || i+n > len(descs) {
			break
		}
		switch {
		case typ == usbDTInterface && n >= 9:
			inVC = descs[i+5] == usbClassVideo && descs[i+6] == usbSubclassControl
		case inVC && typ == uvcCSInterface && n >= 20 && descs[i+2] == uvcVCExtensionUnit:
			var g GUID
			copy(g[:], descs[i+4:i+20])
			units[g] = descs[i+3]
		}
		i += n
	}
	return units
}

// Node is a video node found in sysfs.
type Node struct {
	// Path is the device node, /dev/videoN.
	Path string
	// USBPath is the sysfs directory of the USB device.
	USBPath string
	// Product is the USB product ID.
	Product uint16
	// Units are the device's extension units by GUID.
	Units map[GUID]uint8
}

// SysfsRoot is where video4linux devices are listed; a variable for tests.
var SysfsRoot = "/sys/class/video4linux"

// FindNodes lists the video nodes of USB devices with the given vendor ID,
// in device number order.
func FindNodes(vendor uint16) ([]Node, error) {
	entries, err := os.ReadDir(SysfsRoot)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var nodes []Node
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "video") {
			continue
		}
		usb, err := usbDeviceDir(filepath.Join(SysfsRoot, e.Name()))
		if err != nil {
			continue
		}
		if v, err := readHex(filepath.Join(usb, "idVendor")); err != nil || v != vendor {
			continue
		}
		product, err := readHex(filepath.Join(usb, "idProduct"))
		if err != nil {
			continue
		}
		descs, err := os.ReadFile(filepath.Join(usb, "descriptors"))
		if err != nil {
			continue
		}
		nodes = append(nodes, Node{
			Path:    "/dev/" + e.Name(),
			USBPath: usb,
			Product: product,
			Units:   ExtensionUnits(descs),
		})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodeNumber(nodes[i].Path) < nodeNumber(nodes[j].Path) })
	return nodes, nil
}

func nodeNumber(path string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(filepath.Base(path), "video"))
	return n
}

// usbDeviceDir walks up from a video4linux entry to its USB device, the
// first ancestor with an idVendor file.
func usbDeviceDir(entry string) (string, error) {
	dir, err := filepath.EvalSymlinks(entry)
	if err != nil {
		return "", err
	}
	for d := filepath.Dir(dir); d != "/" && d != "."; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "idVendor")); err == nil {
			return d, nil
		}
	}
	return "", fmt.Errorf("uvc: %s is not a USB device", entry)
}

func readHex(path string) (uint16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 16, 16)
	return uint16(v), err
}
