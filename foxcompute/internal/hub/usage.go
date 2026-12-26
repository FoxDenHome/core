package hub

import (
	"bufio"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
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
	// Efficiency is worked out when somebody asks. nil if nothing was measured, as for
	// announced work, which has no login
	Efficiency *Efficiency `json:"efficiency,omitempty"`
}

// Efficiency is how much of what a claim requested it used. What it used beyond that
// doesn't count, so it can't make up for a time in which it used less.
type Efficiency struct {
	CPUPercent    *float64 `json:"cpu_percent"` // nil if the machine's agent is too old to tell
	MemoryPercent *float64 `json:"memory_percent"`
	// On average
	Threads      *float64 `json:"threads"`
	MemoryGB     *float64 `json:"memory_gb"`
	MemoryPeakGB float64  `json:"memory_peak_gb"`
}

// claimSample is what a claim used for sampleEvery from Time on.
type claimSample struct {
	Claim         string    `json:"claim"`
	Time          time.Time `json:"time"`
	Threads       *float64  `json:"threads,omitempty"`
	CPUPercent    *float64  `json:"cpu_percent,omitempty"` // of the request, never beyond 100
	MemoryGB      *float64  `json:"memory_gb,omitempty"`
	MemoryPercent *float64  `json:"memory_percent,omitempty"`
	MemoryPeakGB  float64   `json:"memory_peak_gb,omitempty"`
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

// usageLine is one line of a file: a sample of a machine or a claim, or a claim that is over.
type usageLine struct {
	Sample      *sample      `json:"sample,omitempty"`
	ClaimSample *claimSample `json:"claim_sample,omitempty"`
	Claim       *UsageClaim  `json:"claim,omitempty"`
}

// mean adds up numbers for their average.
type mean struct {
	sum float64
	n   int
}

func (m *mean) add(v float64) { m.sum += v; m.n++ }

func (m *mean) addKnown(v *float64) {
	if v != nil {
		m.add(*v)
	}
}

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

// claimGather is a claimSample that isn't over yet.
type claimGather struct {
	last                             claimSample // all but the averages
	threads, cpu, memory, memoryUsed mean        // cpu and memoryUsed are percent of the request
}

func (g *claimGather) sample() claimSample {
	s := g.last
	s.Threads, s.CPUPercent, s.MemoryGB, s.MemoryPercent = g.threads.get(), g.cpu.get(), g.memory.get(), g.memoryUsed.get()
	return s
}

// ofRequest is how much of a request was used, in percent.
func ofRequest(used, request float64) float64 { return min(100, 100*used/request) }

// usage is what machines did in the last keepUsage. It is in files of its own, one a day
// that are only ever added to, as the state is written anew on every change. Hub.mu guards it.
type usage struct {
	dir     string
	samples map[string][]sample
	claims  []UsageClaim // that the state no longer has
	open    map[string]*gather
	// By claim
	claimSamples map[string][]claimSample
	openClaims   map[string]*claimGather
	day          string // of the last write
}

const (
	usageDay    = "2006-01-02"
	usageSuffix = ".jsonl"
)

func openUsage(dir string, now time.Time) (*usage, error) {
	u := &usage{
		dir: dir, day: now.UTC().Format(usageDay),
		samples: map[string][]sample{}, open: map[string]*gather{},
		claimSamples: map[string][]claimSample{}, openClaims: map[string]*claimGather{},
	}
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
		if s := l.ClaimSample; s != nil {
			u.claimSamples[s.Claim] = append(u.claimSamples[s.Claim], *s)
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
	for id, all := range u.claimSamples {
		all = slices.DeleteFunc(all, func(s claimSample) bool { return s.Time.Before(from) })
		if u.claimSamples[id] = all; len(all) == 0 {
			delete(u.claimSamples, id)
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

// reportClaim takes in what a claim uses now, of what its machine reported.
func (u *usage) reportClaim(c *Claim, r report.Report, now time.Time) {
	threads, hasCPU := r.ClaimCores[c.Slot]
	memory, hasMemory := r.ClaimMemoryGB[c.Slot]
	if !hasCPU && !hasMemory {
		return
	}
	start := now.UTC().Truncate(sampleEvery)
	g := u.openClaims[c.ID]
	if g != nil && !g.last.Time.Equal(start) {
		u.finishClaim(c.ID, now)
		g = nil
	}
	if g == nil {
		g = &claimGather{last: claimSample{Claim: c.ID, Time: start}}
		u.openClaims[c.ID] = g
	}
	if hasCPU {
		g.threads.add(threads)
		g.cpu.add(ofRequest(threads, float64(c.Want.Threads)))
	}
	if hasMemory {
		g.memory.add(memory)
		g.memoryUsed.add(ofRequest(memory, c.Want.MemoryGB))
		g.last.MemoryPeakGB = max(g.last.MemoryPeakGB, memory)
	}
}

func (u *usage) finishClaim(id string, now time.Time) {
	s := u.openClaims[id].sample()
	delete(u.openClaims, id)
	u.claimSamples[id] = append(u.claimSamples[id], s)
	u.write(usageLine{ClaimSample: &s}, now)
}

// samplesOf is all of a claim's, with the one that isn't over yet.
func (u *usage) samplesOf(id string) []claimSample {
	all := slices.Clip(u.claimSamples[id])
	if g := u.openClaims[id]; g != nil {
		all = append(all, g.sample())
	}
	return all
}

// efficiency of a claim in all of its time, nil if nothing was measured.
func (u *usage) efficiency(id string) *Efficiency {
	all := u.samplesOf(id)
	if len(all) == 0 {
		return nil
	}
	var out Efficiency
	var cpu, memory, threads, gb mean
	for _, s := range all {
		cpu.addKnown(s.CPUPercent)
		memory.addKnown(s.MemoryPercent)
		threads.addKnown(s.Threads)
		gb.addKnown(s.MemoryGB)
		out.MemoryPeakGB = max(out.MemoryPeakGB, s.MemoryPeakGB)
	}
	out.CPUPercent, out.MemoryPercent, out.Threads, out.MemoryGB = cpu.get(), memory.get(), threads.get(), gb.get()
	return &out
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
	for id, g := range u.openClaims {
		if !now.Before(g.last.Time.Add(sampleEvery)) {
			u.finishClaim(id, now)
		}
	}
}

// finishAll is for when the hub stops.
func (u *usage) finishAll(now time.Time) {
	for node := range u.open {
		u.finish(node, now)
	}
	for id := range u.openClaims {
		u.finishClaim(id, now)
	}
}

// nodes are the names of all machines there is something of, in order.
func (u *usage) nodes() []string {
	names := map[string]bool{}
	for name := range u.samples {
		names[name] = true
	}
	for name := range u.open {
		names[name] = true
	}
	return slices.Sorted(maps.Keys(names))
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

// stepFor is how long each point has to be for no more than maxPoints of them.
func stepFor(length time.Duration) time.Duration {
	return sampleEvery * max(1, time.Duration(math.Ceil(float64(length)/float64(sampleEvery*maxPoints))))
}

// ClaimUsage has a number for every step since From, null where nothing was measured.
type ClaimUsage struct {
	Claim         UsageClaim `json:"claim"`
	From          time.Time  `json:"from"`
	To            time.Time  `json:"to"`
	Step          int        `json:"step_s"`
	Threads       []*float64 `json:"threads"`
	MemoryGB      []*float64 `json:"memory_gb"`
	CPUPercent    []*float64 `json:"cpu_percent"` // of the request, as in Efficiency
	MemoryPercent []*float64 `json:"memory_percent"`
}

// ClaimUsage is what a claim used of its request, from its start until now or its end.
func (h *Hub) ClaimUsage(id string) (ClaimUsage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var c UsageClaim
	if i := slices.IndexFunc(h.st.Claims, func(c *Claim) bool { return c.ID == id && c.Node != "" }); i >= 0 {
		c = usageClaim(h.st.Claims[i])
	} else if i := slices.IndexFunc(h.usage.claims, func(c UsageClaim) bool { return c.ID == id }); i >= 0 {
		c = h.usage.claims[i]
	} else {
		return ClaimUsage{}, errors.New("no such claim, or it ended more than 30 days ago")
	}
	c.Efficiency = h.usage.efficiency(id)
	end := c.End
	if end.IsZero() {
		end = h.cfg.Now().UTC()
	}
	// Renewed claims can be older than what is kept
	start := c.Start
	if oldest := end.Add(-keepUsage); start.Before(oldest) {
		start = oldest
	}
	step := stepFor(end.Sub(start))
	out := ClaimUsage{Claim: c, From: start.UTC().Truncate(step), To: end, Step: int(step.Seconds())}
	points := int(end.Sub(out.From)/step) + 1
	threads, memory, cpu, used := make([]mean, points), make([]mean, points), make([]mean, points), make([]mean, points)
	for _, s := range h.usage.samplesOf(id) {
		if i := int(s.Time.Sub(out.From) / step); !s.Time.Before(out.From) && i < points {
			threads[i].addKnown(s.Threads)
			memory[i].addKnown(s.MemoryGB)
			cpu[i].addKnown(s.CPUPercent)
			used[i].addKnown(s.MemoryPercent)
		}
	}
	out.Threads, out.MemoryGB, out.CPUPercent, out.MemoryPercent = values(threads), values(memory), values(cpu), values(used)
	return out, nil
}

func values(all []mean) []*float64 {
	out := make([]*float64, len(all))
	for i := range all {
		out[i] = all[i].get()
	}
	return out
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
	step := stepFor(length)
	out := Usage{From: now.Add(-length).Truncate(step), To: now, Step: int(step.Seconds()), Nodes: []NodeUsage{}, Claims: []UsageClaim{}}
	points := int(now.Sub(out.From)/step) + 1

	for _, name := range h.usage.nodes() {
		if n, ok := h.usage.node(name, out.From, step, points); ok {
			out.Nodes = append(out.Nodes, n)
		}
	}

	// A crash can leave a claim both in the state and in the files
	seen := map[string]bool{}
	add := func(c UsageClaim) {
		if !seen[c.ID] && (c.End.IsZero() || c.End.After(out.From)) {
			seen[c.ID] = true
			c.Efficiency = h.usage.efficiency(c.ID)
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
	out.CPU, out.MemoryGB = values(cpu), values(memory)
	if hasGPU {
		out.GPU = values(gpu)
	}
	return out, found
}
