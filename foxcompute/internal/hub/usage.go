package hub

import (
	"bufio"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

const (
	// Reports are averaged over this long
	sampleEvery = 2 * time.Minute
	keepUsage   = 30 * 24 * time.Hour
	// Most points of a machine that the page gets
	maxPoints = 360
)

// sample is how busy a machine was for sampleEvery from Time on.
type sample struct {
	Node     string    `json:"node"`
	Time     time.Time `json:"time"`
	CPU      float64   `json:"cpu"` // percent
	CPUPeak  float64   `json:"cpu_peak"`
	MemoryGB float64   `json:"memory_gb"`
	// GPU is how busy the busiest one was in percent, nil if no GPU says
	GPU *float64 `json:"gpu,omitempty"`
	// What the machine has, as it may be gone by the time someone looks
	Threads int     `json:"threads"`
	TotalGB float64 `json:"total_gb"`
}

// UsageClaim is a claim that has, or had, a part of a machine.
type UsageClaim struct {
	ID       string    `json:"id"`
	Token    string    `json:"token"`
	Agent    string    `json:"agent"`
	Purpose  string    `json:"purpose"`
	Node     string    `json:"node"`
	Threads  int       `json:"threads"`
	MemoryGB float64   `json:"memory_gb"`
	GPU      bool      `json:"gpu,omitempty"`
	Local    bool      `json:"local,omitempty"` // only announced
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"` // zero while it lasts
}

func usageClaim(c *Claim) UsageClaim {
	u := UsageClaim{
		ID: c.ID, Token: c.Token, Agent: c.Agent, Purpose: c.Purpose, Node: c.Node,
		Threads: c.Want.Threads, MemoryGB: c.Want.MemoryGB, GPU: c.Want.GPU, Local: c.Local, Start: c.Started, End: c.Ended,
	}
	if u.Start.IsZero() { // from before the hub kept that
		u.Start = c.Created
	}
	return u
}

// usageLine is one line of a file: either a sample or a claim that is over.
type usageLine struct {
	Sample *sample     `json:"sample,omitempty"`
	Claim  *UsageClaim `json:"claim,omitempty"`
}

// mean adds up numbers for their average.
type mean struct {
	sum float64
	n   int
}

func (m *mean) add(v float64) { m.sum += v; m.n++ }

// get is nil if there was nothing.
func (m *mean) get() *float64 {
	if m.n == 0 {
		return nil
	}
	v := math.Round(m.sum/float64(m.n)*100) / 100
	return &v
}

func (m *mean) orZero() float64 {
	if v := m.get(); v != nil {
		return *v
	}
	return 0
}

// gather is a sample that isn't over yet.
type gather struct {
	last             sample // all but the averages
	cpu, memory, gpu mean
}

func (g *gather) sample() sample {
	s := g.last
	s.CPU, s.MemoryGB, s.GPU = g.cpu.orZero(), g.memory.orZero(), g.gpu.get()
	return s
}

// usage is what machines did in the last keepUsage. It is in files of its own, one a day
// that are only ever added to, as the state is written anew on every change. Hub.mu guards it.
type usage struct {
	dir     string
	samples map[string][]sample
	claims  []UsageClaim // that the state no longer has
	open    map[string]*gather
	day     string // of the last write
}

const (
	usageDay    = "2006-01-02"
	usageSuffix = ".jsonl"
)

func openUsage(dir string, now time.Time) (*usage, error) {
	u := &usage{dir: dir, samples: map[string][]sample{}, open: map[string]*gather{}, day: now.UTC().Format(usageDay)}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	u.prune(now)
	files, err := filepath.Glob(filepath.Join(dir, "*"+usageSuffix))
	if err != nil {
		return nil, err
	}
	for _, file := range files { // sorted, so the oldest first
		if err := u.read(file); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func (u *usage) read(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // only read
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var l usageLine
		if json.Unmarshal(lines.Bytes(), &l) != nil {
			continue // cut off by a crash
		}
		if l.Sample != nil {
			u.samples[l.Sample.Node] = append(u.samples[l.Sample.Node], *l.Sample)
		}
		if l.Claim != nil {
			u.claims = append(u.claims, *l.Claim)
		}
	}
	return lines.Err()
}

// prune drops what is older than keepUsage.
func (u *usage) prune(now time.Time) {
	from := now.Add(-keepUsage)
	files, _ := filepath.Glob(filepath.Join(u.dir, "*"+usageSuffix))
	for _, file := range files {
		if strings.TrimSuffix(filepath.Base(file), usageSuffix) < from.UTC().Format(usageDay) {
			if err := os.Remove(file); err != nil {
				slog.Error("deleting old usage", "err", err)
			}
		}
	}
	for node, all := range u.samples {
		all = slices.DeleteFunc(all, func(s sample) bool { return s.Time.Before(from) })
		if u.samples[node] = all; len(all) == 0 {
			delete(u.samples, node)
		}
	}
	u.claims = slices.DeleteFunc(u.claims, func(c UsageClaim) bool { return c.End.Before(from) })
}

func (u *usage) write(l usageLine, now time.Time) {
	if day := now.UTC().Format(usageDay); day != u.day {
		u.day = day
		u.prune(now)
	}
	b, err := json.Marshal(l)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(filepath.Join(u.dir, u.day+usageSuffix), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, err = f.Write(append(b, '\n'))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	}
	if err != nil {
		slog.Error("writing the usage", "err", err)
	}
}

// report takes in how busy a machine is now.
func (u *usage) report(r report.Report, now time.Time) {
	start := now.UTC().Truncate(sampleEvery)
	g := u.open[r.Hostname]
	if g != nil && !g.last.Time.Equal(start) {
		u.finish(r.Hostname, now)
		g = nil
	}
	if g == nil {
		g = &gather{last: sample{Node: r.Hostname, Time: start}}
		u.open[r.Hostname] = g
	}
	g.last.Threads, g.last.TotalGB = r.CPU.Threads, r.Memory.TotalGB
	g.last.CPUPeak = max(g.last.CPUPeak, r.Load.CPUPercent)
	g.cpu.add(r.Load.CPUPercent)
	g.memory.add(max(0, r.Memory.TotalGB-r.Memory.AvailableGB))
	busiest := -1
	for _, gpu := range r.GPUs {
		if gpu.BusyPercent != nil {
			busiest = max(busiest, *gpu.BusyPercent)
		}
	}
	if busiest >= 0 {
		g.gpu.add(float64(busiest))
	}
}

func (u *usage) finish(node string, now time.Time) {
	s := u.open[node].sample()
	delete(u.open, node)
	u.samples[node] = append(u.samples[node], s)
	u.write(usageLine{Sample: &s}, now)
}

// tick finishes the samples of machines that stopped reporting.
func (u *usage) tick(now time.Time) {
	for node, g := range u.open {
		if !now.Before(g.last.Time.Add(sampleEvery)) {
			u.finish(node, now)
		}
	}
}

// ended keeps a claim that the state is about to forget.
func (u *usage) ended(c *Claim, now time.Time) {
	if c.Node == "" { // never left the queue
		return
	}
	past := usageClaim(c)
	u.claims = append(u.claims, past)
	u.write(usageLine{Claim: &past}, now)
}

// NodeUsage has a number for every step since Usage.From, null where the machine was off.
type NodeUsage struct {
	Name     string     `json:"name"`
	Threads  int        `json:"threads"`
	TotalGB  float64    `json:"total_gb"`
	CPU      []*float64 `json:"cpu"` // percent
	CPUPeak  []*float64 `json:"cpu_peak"`
	MemoryGB []*float64 `json:"memory_gb"`
	GPU      []*float64 `json:"gpu,omitempty"` // percent, left out if there never was a number
}

type Usage struct {
	From   time.Time    `json:"from"`
	To     time.Time    `json:"to"`
	Step   int          `json:"step_s"`
	Nodes  []NodeUsage  `json:"nodes"`
	Claims []UsageClaim `json:"claims"`
}

// Usage is how busy the machines were in the last hours, and with which claims.
func (h *Hub) Usage(hours int) (Usage, error) {
	length := time.Duration(hours) * time.Hour
	if hours < 1 || length > keepUsage {
		return Usage{}, errors.New("usage is kept for 30 days")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.cfg.Now().UTC()
	step := sampleEvery * time.Duration(math.Ceil(float64(length)/float64(sampleEvery*maxPoints)))
	out := Usage{From: now.Add(-length).Truncate(step), To: now, Step: int(step.Seconds()), Nodes: []NodeUsage{}, Claims: []UsageClaim{}}
	points := int(now.Sub(out.From)/step) + 1

	names := map[string]bool{}
	for name := range h.usage.samples {
		names[name] = true
	}
	for name := range h.usage.open {
		names[name] = true
	}
	for name := range names {
		if n, ok := h.usage.node(name, out.From, step, points); ok {
			out.Nodes = append(out.Nodes, n)
		}
	}
	slices.SortFunc(out.Nodes, func(a, b NodeUsage) int { return strings.Compare(a.Name, b.Name) })

	// A crash can leave a claim both in the state and in the files
	seen := map[string]bool{}
	add := func(c UsageClaim) {
		if !seen[c.ID] && (c.End.IsZero() || c.End.After(out.From)) {
			seen[c.ID] = true
			out.Claims = append(out.Claims, c)
		}
	}
	for _, c := range h.st.Claims {
		if c.Node != "" {
			add(usageClaim(c))
		}
	}
	for _, c := range h.usage.claims {
		add(c)
	}
	slices.SortFunc(out.Claims, func(a, b UsageClaim) int {
		if d := a.Start.Compare(b.Start); d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (u *usage) node(name string, from time.Time, step time.Duration, points int) (NodeUsage, bool) {
	cpu, memory, gpu := make([]mean, points), make([]mean, points), make([]mean, points)
	out := NodeUsage{Name: name, CPUPeak: make([]*float64, points)}
	found, hasGPU := false, false
	add := func(s sample) {
		i := int(s.Time.Sub(from) / step)
		if s.Time.Before(from) || i >= points {
			return
		}
		found = true
		out.Threads, out.TotalGB = s.Threads, s.TotalGB
		cpu[i].add(s.CPU)
		memory[i].add(s.MemoryGB)
		if out.CPUPeak[i] == nil || s.CPUPeak > *out.CPUPeak[i] {
			out.CPUPeak[i] = &s.CPUPeak
		}
		if s.GPU != nil {
			hasGPU = true
			gpu[i].add(*s.GPU)
		}
	}
	for _, s := range u.samples[name] {
		add(s)
	}
	if g := u.open[name]; g != nil {
		add(g.sample())
	}
	get := func(all []mean) []*float64 {
		values := make([]*float64, points)
		for i := range all {
			values[i] = all[i].get()
		}
		return values
	}
	out.CPU, out.MemoryGB = get(cpu), get(memory)
	if hasGPU {
		out.GPU = get(gpu)
	}
	return out, found
}
