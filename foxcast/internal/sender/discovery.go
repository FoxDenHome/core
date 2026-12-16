package sender

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/FoxDenHome/core/foxcast/internal/mdns"
	"github.com/grandcat/zeroconf"
)

// AirPlayDevice represents a discovered AirPlay receiver.
type AirPlayDevice struct {
	Name            string
	Model           string
	IP              string
	Port            int
	DeviceID        string
	Features        uint64
	FeaturesEx      FeatureSet
	FEX             string
	PK              string // hex-encoded Ed25519 public key
	Flags           uint64
	SourceVersion   string
	ProtocolVersion string
	VV              uint64
	PI              string
	PSI             string
	RawTXT          map[string]string
}

// FeatureSet is AirPlay's arbitrary-length, little-endian feature bit vector.
// mDNS publishes it as base64 in fex; /info publishes the same representation
// as featuresEx.
type FeatureSet []byte

// Has reports whether the numbered AirPlay feature bit is set.
func (f FeatureSet) Has(bit uint) bool {
	byteIndex := bit / 8
	return byteIndex < uint(len(f)) && f[byteIndex]&(1<<uint(bit%8)) != 0
}

// Low64 returns the legacy 64-bit prefix of the feature vector.
func (f FeatureSet) Low64() uint64 {
	var low [8]byte
	copy(low[:], f)
	return binary.LittleEndian.Uint64(low[:])
}

func (f FeatureSet) clone() FeatureSet {
	return append(FeatureSet(nil), f...)
}

// UnmarshalPlist accepts both the base64 string used by current Apple
// receivers and data values used by some third-party implementations.
func (f *FeatureSet) UnmarshalPlist(unmarshal func(interface{}) error) error {
	var encoded string
	if err := unmarshal(&encoded); err == nil {
		decoded, err := decodeFeatureSet(encoded)
		if err != nil {
			return err
		}
		*f = decoded
		return nil
	}

	var data []byte
	if err := unmarshal(&data); err != nil {
		return err
	}
	*f = append((*f)[:0], data...)
	return nil
}

// DiscoverAirPlayDevices browses the local network for AirPlay receivers.
func DiscoverAirPlayDevices(ctx context.Context) ([]AirPlayDevice, error) {
	var devices []AirPlayDevice
	err := mdns.Browse(ctx, "_airplay._tcp", func(entry *zeroconf.ServiceEntry) {
		if dev := parseServiceEntry(entry); dev != nil {
			devices = append(devices, *dev)
		}
	})
	return devices, err
}

func parseServiceEntry(entry *zeroconf.ServiceEntry) *AirPlayDevice {
	if len(entry.AddrIPv4) == 0 && len(entry.AddrIPv6) == 0 {
		return nil
	}

	dev := &AirPlayDevice{
		Name: mdns.UnescapeName(entry.Instance),
		Port: entry.Port,
	}

	if len(entry.AddrIPv4) > 0 {
		dev.IP = entry.AddrIPv4[0].String()
	} else if len(entry.AddrIPv6) > 0 {
		dev.IP = entry.AddrIPv6[0].String()
	}

	populateDeviceFromTXT(dev, mdns.ParseTXT(entry.Text))

	return dev
}

func populateDeviceFromTXT(dev *AirPlayDevice, txt map[string]string) {
	dev.RawTXT = cloneTXT(txt)
	dev.Model = txt["model"]
	dev.DeviceID = txt["deviceid"]
	dev.PK = txt["pk"]
	dev.FEX = txt["fex"]
	dev.SourceVersion = txt["srcvers"]
	dev.ProtocolVersion = txt["protovers"]
	dev.PI = txt["pi"]
	dev.PSI = txt["psi"]

	if dev.FEX != "" {
		dev.FeaturesEx, _ = decodeFeatureSet(dev.FEX)
	}
	if f := txt["features"]; f != "" {
		dev.Features = parseFeatures(f)
	} else {
		dev.Features = dev.FeaturesEx.Low64()
	}
	if f := txt["flags"]; f != "" {
		dev.Flags, _ = strconv.ParseUint(f, 0, 64)
	}
	if vv := txt["vv"]; vv != "" {
		dev.VV, _ = strconv.ParseUint(vv, 0, 64)
	}
}

func cloneTXT(txt map[string]string) map[string]string {
	if txt == nil {
		return nil
	}
	clone := make(map[string]string, len(txt))
	for key, value := range txt {
		clone[key] = value
	}
	return clone
}

// parseFeatures parses AirPlay's legacy "0xLOW32,0xHIGH32" wire value.
func parseFeatures(s string) uint64 {
	parts := strings.Split(s, ",")
	if len(parts) != 2 {
		v, _ := strconv.ParseUint(strings.TrimSpace(s), 0, 64)
		return v
	}
	lo, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 0, 32)
	if err != nil {
		return 0
	}
	hi, err := strconv.ParseUint(strings.TrimSpace(parts[1]), 0, 32)
	if err != nil {
		return 0
	}
	return hi<<32 | lo
}

func decodeFeatureSet(s string) (FeatureSet, error) {
	s = strings.TrimSpace(s)
	decoded, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		decoded, err = base64.StdEncoding.DecodeString(s)
	}
	if err != nil {
		return nil, fmt.Errorf("decode AirPlay extended features: %w", err)
	}
	return FeatureSet(decoded), nil
}

// AirPlay feature bit numbers (see docs/02-discovery.md), for HasFeature.
const (
	featureBitVideo         uint = 0
	featureBitScreen        uint = 7
	featureBitScreenRotate  uint = 8
	featureBitAudio         uint = 9
	featureBitFPSAP25       uint = 14
	featureBitMFiAuth       uint = 26
	featureBitLegacyPairing uint = 27
	// Apple's APEndpointDisplayDescription defaulting path uses feature 28 to
	// select a 1920x1080 display when the receiver omits displays[]; without it,
	// the legacy default is 1280x720.
	featureBitDefaultDisplay1080p uint = 28
	featureBitCoreUtilsPairing    uint = 38
	featureBitSystemPairing       uint = 43
	featureBitHomeKitPairing      uint = 46
	featureBitTransientPairing    uint = 48
	featureBitMFiPairSetup        uint = 51
)

// Feature masks for the low 64 feature bits.
const (
	FeatureVideo            uint64 = 1 << featureBitVideo
	FeatureScreen           uint64 = 1 << featureBitScreen
	FeatureScreenRotate     uint64 = 1 << featureBitScreenRotate
	FeatureAudio            uint64 = 1 << featureBitAudio
	FeatureFPSAP25          uint64 = 1 << featureBitFPSAP25
	FeatureLegacyPairing    uint64 = 1 << featureBitLegacyPairing
	FeatureSystemPairing    uint64 = 1 << featureBitSystemPairing
	FeatureHomeKitPairing   uint64 = 1 << featureBitHomeKitPairing
	FeatureTransientPairing uint64 = 1 << featureBitTransientPairing
)

func (d *AirPlayDevice) SupportsScreen() bool {
	return d.HasFeature(featureBitScreen)
}

// SupportsScreen reports screen mirroring support (bit 7) in /info.
func (i *ReceiverInfo) SupportsScreen() bool {
	return i.HasFeature(featureBitScreen)
}

// SupportsAudio reports AirPlay audio support (bit 9), which speakers and
// video receivers alike advertise.
func (d *AirPlayDevice) SupportsAudio() bool {
	return d.HasFeature(featureBitAudio)
}

// SupportsVideo reports AirPlay video (URL playback) support (bit 0), which
// audio-only receivers such as speakers lack.
func (d *AirPlayDevice) SupportsVideo() bool {
	return d.HasFeature(featureBitVideo)
}

// HasFeature reports whether a legacy or extended advertised feature is set.
func (d *AirPlayDevice) HasFeature(bit uint) bool {
	if d == nil {
		return false
	}
	if bit < 64 {
		return d.Features&(uint64(1)<<bit) != 0
	}
	return d.FeaturesEx.Has(bit)
}

// HasFeature reports whether a legacy or extended /info feature is set.
func (i *ReceiverInfo) HasFeature(bit uint) bool {
	if i == nil {
		return false
	}
	if bit < 64 {
		return i.Features&(uint64(1)<<bit) != 0
	}
	return i.FeaturesEx.Has(bit)
}

func (d *AirPlayDevice) SupportsTransientPairing() bool {
	return d != nil && supportsTransientPairing(d.Features)
}

func (i *ReceiverInfo) SupportsTransientPairing() bool {
	return i != nil && (i.HasFeature(featureBitSystemPairing) || i.HasFeature(featureBitTransientPairing))
}

func supportsTransientPairing(features uint64) bool {
	return features&(FeatureTransientPairing|FeatureSystemPairing) != 0
}

// SupportsLegacyPairing reports the original HKP pairing feature (bit 27).
func (d *AirPlayDevice) SupportsLegacyPairing() bool {
	return d != nil && d.HasFeature(featureBitLegacyPairing)
}

// SupportsLegacyPairing reports the original HKP pairing feature (bit 27).
func (i *ReceiverInfo) SupportsLegacyPairing() bool {
	return i != nil && i.HasFeature(featureBitLegacyPairing)
}

// usesModernPairing reports whether the receiver can use the first-party
// CoreUtils/HAP profile directly. Third-party receivers retain HKP type 3 and
// legacy session setup even when they copy the modern pairing feature bits.
func (i *ReceiverInfo) usesModernPairing() bool {
	if i == nil {
		return false
	}
	coreUtils := i.HasFeature(featureBitCoreUtilsPairing) || i.HasFeature(featureBitSystemPairing) ||
		i.HasFeature(featureBitHomeKitPairing) || i.HasFeature(featureBitTransientPairing)
	thirdParty := i.HasFeature(featureBitMFiAuth) || i.HasFeature(featureBitMFiPairSetup)
	return coreUtils && !thirdParty
}

// PrefersLegacyPairing reports whether protocol probing classified the
// receiver for the original HKP type 3 pairing flow.
func (i *ReceiverInfo) PrefersLegacyPairing() bool {
	return i != nil && !i.usesModernPairing()
}

func (d *AirPlayDevice) SupportsFairPlaySAP() bool {
	return d != nil && d.HasFeature(featureBitFPSAP25)
}

func (i *ReceiverInfo) SupportsFairPlaySAP() bool {
	return i != nil && i.HasFeature(featureBitFPSAP25)
}
