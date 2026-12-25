// Package cpugen names a CPU's microarchitecture, which its model name often
// doesn't tell (all the more in VMs).
package cpugen

import "strings"

type Gen struct {
	Name string
	Year int
}

type span struct {
	from, to int
	gen      Gen
}

var amd = map[int][]span{
	0x17: {
		{0x08, 0x08, Gen{"Zen+ (Pinnacle Ridge)", 2018}},
		{0x18, 0x18, Gen{"Zen+ (Picasso)", 2019}},
		{0x00, 0x2f, Gen{"Zen", 2017}},
		{0x30, 0x3f, Gen{"Zen 2 (Rome)", 2019}},
		{0x40, 0xaf, Gen{"Zen 2", 2019}},
	},
	0x19: {
		{0x00, 0x0f, Gen{"Zen 3 (Milan)", 2021}},
		{0x10, 0x1f, Gen{"Zen 4 (Genoa)", 2022}},
		{0x20, 0x2f, Gen{"Zen 3 (Vermeer)", 2020}},
		{0x40, 0x4f, Gen{"Zen 3+ (Rembrandt)", 2022}},
		{0x50, 0x5f, Gen{"Zen 3 (Cezanne)", 2021}},
		{0x60, 0x6f, Gen{"Zen 4 (Raphael)", 2022}},
		{0x70, 0x7f, Gen{"Zen 4 (Phoenix/Hawk Point)", 2023}},
		{0xa0, 0xaf, Gen{"Zen 4c (Bergamo/Siena)", 2023}},
	},
	0x1a: {
		{0x00, 0x0f, Gen{"Zen 5 (Turin)", 2024}},
		{0x10, 0x1f, Gen{"Zen 5c (Turin Dense)", 2024}},
		{0x20, 0x2f, Gen{"Zen 5 (Strix Point)", 2024}},
		{0x40, 0x4f, Gen{"Zen 5 (Granite Ridge)", 2024}},
		{0x60, 0x6f, Gen{"Zen 5 (Krackan Point)", 2025}},
		{0x70, 0x7f, Gen{"Zen 5 (Strix Halo)", 2025}},
	},
}

var intel = map[int]Gen{
	0x2a: {"Sandy Bridge", 2011}, 0x2d: {"Sandy Bridge-EP", 2012},
	0x3a: {"Ivy Bridge", 2012}, 0x3e: {"Ivy Bridge-EP", 2013},
	0x3c: {"Haswell", 2013}, 0x45: {"Haswell", 2013}, 0x46: {"Haswell", 2013}, 0x3f: {"Haswell-EP", 2014},
	0x3d: {"Broadwell", 2015}, 0x47: {"Broadwell", 2015}, 0x4f: {"Broadwell-EP", 2016}, 0x56: {"Broadwell-DE", 2015},
	0x4e: {"Skylake", 2015}, 0x5e: {"Skylake", 2015},
	0x8e: {"Kaby/Coffee/Whiskey Lake", 2017}, 0x9e: {"Kaby/Coffee Lake", 2017},
	0xa5: {"Comet Lake", 2020}, 0xa6: {"Comet Lake", 2020},
	0x6a: {"Ice Lake-SP", 2021}, 0x6c: {"Ice Lake-D", 2022}, 0x7d: {"Ice Lake", 2019}, 0x7e: {"Ice Lake", 2019},
	0x8c: {"Tiger Lake", 2020}, 0x8d: {"Tiger Lake", 2021}, 0xa7: {"Rocket Lake", 2021},
	0x97: {"Alder Lake", 2021}, 0x9a: {"Alder Lake", 2022}, 0xbe: {"Alder Lake-N", 2023},
	0xb7: {"Raptor Lake", 2022}, 0xba: {"Raptor Lake", 2023}, 0xbf: {"Raptor Lake", 2023},
	0xaa: {"Meteor Lake", 2023}, 0xac: {"Meteor Lake", 2023},
	0xc5: {"Arrow Lake", 2024}, 0xc6: {"Arrow Lake", 2024}, 0xbd: {"Lunar Lake", 2024},
	0x8f: {"Sapphire Rapids", 2023}, 0xcf: {"Emerald Rapids", 2023},
	0xad: {"Granite Rapids", 2024}, 0xae: {"Granite Rapids-D", 2025}, 0xaf: {"Sierra Forest", 2024},
}

var arm = map[int]Gen{
	0xd08: {"Cortex-A72", 2016}, 0xd0c: {"Neoverse N1", 2019}, 0xd40: {"Neoverse V1", 2021},
	0xd49: {"Neoverse N2", 2021}, 0xd4f: {"Neoverse V2", 2022}, 0xd0b: {"Cortex-A76", 2018},
	0xd84: {"Neoverse V3", 2024}, 0xd8e: {"Neoverse N3", 2024},
}

// X86 looks up a CPU by the vendor, family, model and stepping of /proc/cpuinfo.
func X86(vendor string, family, model, stepping int) (Gen, bool) {
	switch vendor {
	case "AuthenticAMD":
		for _, s := range amd[family] {
			if model >= s.from && model <= s.to {
				return s.gen, true
			}
		}
	case "GenuineIntel":
		if family != 6 {
			return Gen{}, false
		}
		if model == 0x55 { // three generations in one model number
			switch {
			case stepping <= 4:
				return Gen{"Skylake-SP/D", 2017}, true
			case stepping <= 7:
				return Gen{"Cascade Lake-SP", 2019}, true
			default:
				return Gen{"Cooper Lake-SP", 2020}, true
			}
		}
		g, ok := intel[model]
		return g, ok
	}
	return Gen{}, false
}

// ARM looks up a core designed by ARM (implementer 0x41) by its part number.
func ARM(implementer, part int) (Gen, bool) {
	if implementer != 0x41 {
		return Gen{}, false
	}
	g, ok := arm[part]
	return g, ok
}

var apple = map[string]int{"M1": 2020, "M2": 2022, "M3": 2023, "M4": 2024, "M5": 2025}

// Apple looks up Apple's chips by their full name, such as Apple M1 Pro.
func Apple(brand string) (Gen, bool) {
	f := strings.Fields(brand)
	if len(f) < 2 || f[0] != "Apple" || apple[f[1]] == 0 {
		return Gen{}, false
	}
	return Gen{"Apple " + f[1], apple[f[1]]}, true
}

var levels = [][]string{
	{"cx16", "lahf_lm", "popcnt", "sse4_1", "sse4_2", "ssse3"},
	{"avx", "avx2", "bmi1", "bmi2", "f16c", "fma", "abm", "movbe", "xsave"},
	{"avx512f", "avx512bw", "avx512cd", "avx512dq", "avx512vl"},
}

// Level is the x86-64 microarchitecture level (x86-64-v1 to v4) the flags amount to.
func Level(flags map[string]bool) int {
	level := 1
	for _, need := range levels {
		for _, f := range need {
			if !flags[f] {
				return level
			}
		}
		level++
	}
	return level
}
