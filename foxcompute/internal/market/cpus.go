package market

import (
	"regexp"
	"strings"
)

// Hetzner only names the CPU, not how many threads it has. These are the ones in its
// auction, and in what may get there; one that isn't here is offered with 0 threads.
var cpuThreads = map[string]int{
	"core i5-12500": 12, "core i5-13500": 20,
	"core i7-6700": 8, "core i7-6700k": 8, "core i7-7700": 8, "core i7-7700k": 8, "core i7-8700": 12, "core i7-8700k": 12,
	"core i9-9900k": 16, "core i9-12900k": 24, "core i9-13900": 32, "core i9-13900k": 32,
	"core ultra 7 265": 20,

	"xeon e3-1245v5": 8, "xeon e3-1270v5": 8, "xeon e3-1275v5": 8, "xeon e3-1270v6": 8, "xeon e3-1275v6": 8,
	"xeon e5-1650v2": 12, "xeon e5-1650v3": 12, "xeon e5-1650v4": 12,
	"xeon e-2176g": 12, "xeon e-2276g": 12, "xeon e-2288g": 16,
	"xeon w-2145": 16, "xeon w-2245": 16, "xeon w-2295": 36,
	"xeon gold 5412u": 48,

	"ryzen 5 3600":  12,
	"ryzen 7 1700x": 16, "ryzen 7 pro 1700x": 16, "ryzen 7 3700x": 16, "ryzen 7 7700": 16, "ryzen 7 pro 8700ge": 16,
	"ryzen 9 3900": 24, "ryzen 9 5950x": 32, "ryzen 9 7950x3d": 32, "ryzen 9 9950x": 32,
	"epyc 7401p": 48, "epyc 7502p": 64, "epyc 7502": 64, "epyc 9454p": 96,
}

var (
	cpuNoise = strings.NewReplacer("®", "", "™", "", "(r)", "", "(tm)", "", " v", "v")
	cpuName  = regexp.MustCompile(`(core|xeon|ryzen|epyc) .*`)
)

// threadsOf looks up the CPU a text like "Intel® Core™ i7-920 Quad-Core" starts with.
func threadsOf(text string) int {
	name := cpuName.FindString(strings.Join(strings.Fields(cpuNoise.Replace(strings.ToLower(text))), " "))
	words := strings.Fields(name)
	for n := len(words); n > 0; n-- {
		if t := cpuThreads[strings.Join(words[:n], " ")]; t > 0 {
			return t
		}
	}
	return 0
}
