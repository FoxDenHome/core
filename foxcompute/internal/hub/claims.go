package hub

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

const (
	maxClaim     = 24 * time.Hour
	defaultClaim = 2 * time.Hour
	// How long a claim may wait for room before it is dropped
	maxQueue  = 12 * time.Hour // enough for a night of quiet hours
	keepEnded = 24 * time.Hour
	// Machines that haven't reported for this long are gone for good
	forgetAfter = 30 * 24 * time.Hour
)

// Room is what claims can still get of a machine.
type Room struct {
	Threads  int     `json:"threads"`
	MemoryGB float64 `json:"memory_gb"`
}

// claimsOn is all that takes a part of a machine: claims with a login, and announced ones.
func (h *Hub) claimsOn(node string) []*Claim {
	var out []*Claim
	for _, c := range h.st.Claims {
		if c.State == ClaimActive && c.Node == node {
			out = append(out, c)
		}
	}
	return out
}

// loginsOn is the claims that run in foxcompute.slice, unlike those only announced.
func (h *Hub) loginsOn(node string) []*Claim {
	return slices.DeleteFunc(h.claimsOn(node), func(c *Claim) bool { return c.Local })
}

// offers is what claims can have of a machine without any on it.
func (h *Hub) offers(n *Node) Room {
	keeps := h.reserve(n)
	return Room{max(0, n.Report.CPU.Threads-keeps.Threads), max(0, n.Report.Memory.TotalGB-keeps.MemoryGB)}
}

// room is what is left of a machine after its reserve and what the claims on it
// requested; their limits don't count. Memory is also limited by what is really
// free, or used by claims beyond their requests, who have to give it back.
func (h *Hub) room(n *Node) Room {
	r := n.Report
	out := h.offers(n)
	available := r.Memory.AvailableGB
	for _, c := range h.claimsOn(r.Hostname) {
		if c.Want.Exclusive {
			return Room{}
		}
		out.Threads -= c.Want.Threads
		out.MemoryGB -= c.Want.MemoryGB
		available += max(0, r.ClaimMemoryGB[c.Slot]-c.Want.MemoryGB)
	}
	out.MemoryGB = min(out.MemoryGB, available)
	return Room{max(0, out.Threads), max(0, out.MemoryGB)}
}

// suits says why a machine could never take a claim, "" if it can.
func (h *Hub) suits(n *Node, w Want, minutes int) string {
	r, offers := n.Report, h.offers(n)
	switch {
	case w.Node != "" && w.Node != r.Hostname:
		return "not the machine asked for"
	case cmp.Or(w.OS, report.Linux) != cmp.Or(r.System.Platform, report.Linux):
		return "runs " + cmp.Or(r.System.Platform, report.Linux) + ", which a claim has to ask for with os"
	case !h.enabled(n):
		return "is disabled"
	case w.Arch != "" && w.Arch != r.CPU.Arch:
		return "is " + r.CPU.Arch
	case w.RunsArch != "" && !r.CPU.Runs(w.RunsArch):
		return "can't run " + w.RunsArch + ", not even emulated"
	case w.Threads > offers.Threads:
		return fmt.Sprintf("offers %d threads", offers.Threads)
	case w.MemoryGB > offers.MemoryGB:
		return fmt.Sprintf("offers %.0f GB of memory", offers.MemoryGB)
	case w.Level > r.CPU.Level:
		return fmt.Sprintf("is x86-64-v%d", r.CPU.Level)
	case w.KVM && !r.System.KVM:
		return "has no KVM"
	case w.Untrusted && !h.untrusted(n):
		return "takes no untrusted claims"
	}
	for _, f := range w.Features {
		if !slices.Contains(r.CPU.Features, f) {
			return "lacks " + f
		}
	}
	for _, t := range w.Tools {
		if !slices.Contains(r.System.Tools, t) {
			return "has no " + t
		}
	}
	if w.GPU {
		best := -1.0
		for _, g := range r.GPUs {
			best = max(best, g.VRAMGB)
		}
		if best < w.VRAMGB || len(r.GPUs) == 0 {
			return "has no such GPU"
		}
	}
	longest := h.settings(r.Hostname).Quiet.longest(h.cfg.Now())
	if longest > 0 && time.Duration(minutes)*time.Minute > longest {
		return fmt.Sprintf("is open for %d minutes at a time, between quiet hours", int(longest.Minutes()))
	}
	return ""
}

// minBattery is the charge in percent that a machine needs to take new claims, plugged in or not.
const minBattery = 30

// unpowered says why a machine's battery keeps it from taking new claims, "" if it doesn't.
func unpowered(s report.System) string {
	if s.OnBattery {
		return "on battery"
	}
	if p := s.BatteryPercent; p != nil && *p < minBattery {
		return fmt.Sprintf("battery at %d%%, below %d%%", *p, minBattery)
	}
	return ""
}

// unavailable says why a machine takes no work now, "" if it does. What is on it already may
// only finish, in the time it has.
func (h *Hub) unavailable(n *Node) string {
	if why := h.closed(n); why != "" {
		return why
	}
	if !h.online(n) {
		return "offline"
	}
	return unpowered(n.Report.System)
}

// blocked says why a machine that suits can't take the claim now, "" if it can.
func (h *Hub) blocked(n *Node, w Want, minutes int) string {
	r := n.Report
	if why := h.unavailable(n); why != "" {
		return why
	}
	if at := h.closesAt(r.Hostname); !at.IsZero() && h.cfg.Now().Add(time.Duration(minutes)*time.Minute).After(at) {
		return "quiet hours start at " + at.Format(time.RFC3339) + ", before the claim would end"
	}
	on := h.claimsOn(r.Hostname)
	if h.freeSlot(n) == 0 {
		return "no login left"
	}
	if w.Exclusive && len(on) > 0 {
		return "has other claims"
	}
	room := h.room(n)
	switch {
	case w.Threads > room.Threads:
		return fmt.Sprintf("%d threads left", room.Threads)
	case w.MemoryGB > room.MemoryGB:
		return fmt.Sprintf("%.1f GB of memory left", room.MemoryGB)
	}
	if w.DiskGB > 0 {
		best := 0.0
		for _, d := range r.Disks {
			if d.FS != "tmpfs" {
				best = max(best, d.FreeGB)
			}
		}
		if best < w.DiskGB {
			return fmt.Sprintf("%.0f GB of disk left", best)
		}
	}
	return ""
}

// score prefers machines that are fast, new and idle.
func (h *Hub) score(n *Node) float64 {
	r := n.Report
	idle := float64(h.room(n).Threads) * (1 - r.Load.CPUPercent/100)
	age := 1.0
	if r.CPU.Year > 0 {
		age = 1 + max(0, float64(r.CPU.Year-2014))/10
	}
	return (1 + idle) * age * h.priority(n)
}

// nativeFactor is how much better a machine is that needn't emulate what the claim runs.
const nativeFactor = 8

func (h *Hub) pick(w Want, minutes int) *Node {
	var best *Node
	var bestScore float64
	for _, n := range h.st.Nodes {
		if h.suits(n, w, minutes) != "" || h.blocked(n, w, minutes) != "" {
			continue
		}
		s := h.score(n)
		if w.RunsArch == n.Report.CPU.Arch {
			s *= nativeFactor
		}
		if best == nil || s > bestScore ||
			(s == bestScore && n.Report.Hostname < best.Report.Hostname) {
			best, bestScore = n, s
		}
	}
	return best
}

// schedule ends what is over and gives queued claims room, the oldest first. A
// claim that doesn't fit doesn't hold up smaller ones behind it. h.mu is held.
func (h *Hub) schedule() (changed bool) {
	now := h.cfg.Now().UTC()
	for _, c := range h.st.Claims {
		if (c.State == ClaimActive || c.State == ClaimQueued) && !now.Before(c.Expires) {
			c.State, c.Ended, changed = ClaimExpired, now, true
		}
	}
	changed = h.endLost(now) || changed
	for _, c := range h.st.Claims {
		if c.State != ClaimQueued {
			continue
		}
		if n := h.pick(c.Want, c.Minutes); n != nil {
			c.Slot = h.freeSlot(n)
			c.State, c.Node, c.Started = ClaimActive, n.Report.Hostname, now
			c.Expires = now.Add(time.Duration(c.Minutes) * time.Minute)
			changed = true
		}
	}
	for name, n := range h.st.Nodes {
		if now.Sub(n.Seen) > forgetAfter {
			delete(h.st.Nodes, name)
			changed = true
		}
	}
	count := len(h.st.Claims) + len(h.st.Notes)
	h.st.Claims = slices.DeleteFunc(h.st.Claims, func(c *Claim) bool {
		if c.Ended.IsZero() || now.Sub(c.Ended) <= keepEnded {
			return false
		}
		h.usage.ended(c, now)
		return true
	})
	h.st.Notes = slices.DeleteFunc(h.st.Notes, func(n *Note) bool { return !now.Before(n.Expires) })
	return changed || count != len(h.st.Claims)+len(h.st.Notes)
}

// Tick ends expired claims when nobody reports.
func (h *Hub) Tick() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.usage.tick(h.cfg.Now())
	if h.schedule() {
		h.saveOrLog()
	}
}

// Claim asks for part of a machine. If there's no room it is queued, unless no
// machine could ever take it.
func (h *Hub) Claim(token, agent, purpose string, w Want, minutes int, queue bool, sshKey string) (Claim, error) {
	if w.Threads < 1 || w.MemoryGB <= 0 {
		return Claim{}, errors.New("say how many threads and how much memory you need")
	}
	if w.OS != "" && w.OS != report.Linux && w.OS != report.MacOS {
		return Claim{}, errors.New("os is linux or macos")
	}
	w = w.withLimits()
	if w.LimitThreads < float64(w.Threads) || w.LimitMemoryGB < w.MemoryGB {
		return Claim{}, errors.New("a limit can't be below what you request (threads, memory_gb)")
	}
	if strings.TrimSpace(purpose) == "" || strings.TrimSpace(agent) == "" {
		return Claim{}, errors.New("say who you are and what it is for: other agents and people read it")
	}
	if minutes <= 0 {
		minutes = int(defaultClaim.Minutes())
	}
	minutes = min(minutes, int(maxClaim.Minutes()))
	if sshKey != "" {
		if sshKey = plainKey(sshKey); sshKey == "" {
			return Claim{}, errors.New("ssh_key isn't the content of a public key file")
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.schedule()
	var never, notNow []string
	for name, n := range h.st.Nodes {
		if why := h.suits(n, w, minutes); why != "" {
			never = append(never, name+" "+why)
		} else if why := h.blocked(n, w, minutes); why != "" {
			notNow = append(notNow, name+": "+why)
		}
	}
	slices.Sort(never)
	slices.Sort(notNow)
	n := h.pick(w, minutes)
	if n == nil && len(notNow) == 0 {
		return Claim{}, fmt.Errorf("no machine can do that (%s); ask for less, or see search_offers", strings.Join(never, ", "))
	}
	if n == nil && !queue {
		return Claim{}, fmt.Errorf("no room now (%s)", strings.Join(notNow, ", "))
	}
	now := h.cfg.Now().UTC()
	c := &Claim{
		ID: newID("c"), Token: token, Agent: short(agent), Purpose: short(purpose),
		Want: w, State: ClaimQueued, Minutes: minutes, Created: now, Expires: now.Add(maxQueue), SSHKey: sshKey,
	}
	h.st.Claims = append(h.st.Claims, c)
	h.schedule() // it is the last in the queue, but whatever it fits on is free
	return *c, h.save()
}

// Announce records work that runs on a machine without going through foxcompute, so that
// others see it, and claims leave it its part. It is never refused or queued for lack of
// room: the hub has no say in whether the work runs, only what to tell who starts it.
func (h *Hub) Announce(token, agent, purpose string, w Want, minutes int) (Granted, error) {
	if w.Threads < 1 || w.MemoryGB <= 0 {
		return Granted{}, errors.New("say how many threads and how much memory you'll use")
	}
	if strings.TrimSpace(purpose) == "" || strings.TrimSpace(agent) == "" {
		return Granted{}, errors.New("say who you are and what it is for: other agents and people read it")
	}
	if minutes <= 0 {
		minutes = int(defaultClaim.Minutes())
	}
	minutes = min(minutes, int(maxClaim.Minutes()))
	h.mu.Lock()
	defer h.mu.Unlock()
	h.schedule()
	n := h.st.Nodes[w.Node]
	if n == nil { // machines report their host name, which often is only the first part
		name, _, _ := strings.Cut(w.Node, ".")
		n = h.st.Nodes[name]
	}
	if n == nil {
		return Granted{}, notFound(fmt.Sprintf("no machine %q; node is the name of the one you are on, as list_compute has it (usually what hostname prints). If it isn't in there, there's nothing to announce", w.Node))
	}
	w.Node = n.Report.Hostname
	crowded := h.crowded(n, w)
	now := h.cfg.Now().UTC()
	c := &Claim{
		ID: newID("c"), Token: token, Agent: short(agent), Purpose: short(purpose), Want: w, Local: true,
		State: ClaimActive, Node: w.Node, Minutes: minutes, Created: now, Started: now,
		Expires: now.Add(time.Duration(minutes) * time.Minute),
	}
	h.st.Claims = append(h.st.Claims, c)
	g := h.grantedLocal(*c)
	g.Next = crowded + g.Next
	return g, h.save()
}

// crowded is what to tell who announces work that the machine has no room for, "" if it does.
func (h *Hub) crowded(n *Node, w Want) string {
	if slices.ContainsFunc(h.claimsOn(n.Report.Hostname), func(c *Claim) bool { return c.Want.Exclusive }) {
		return "Someone has claimed this machine for themselves, likely for a benchmark that your work would spoil: wait until that is over, or claim_compute another one. "
	}
	if room := h.room(n); w.Threads > room.Threads || w.MemoryGB > room.MemoryGB {
		return fmt.Sprintf("That is more than is left here (%d threads, %.1f GB): use less, wait for others to finish, or claim_compute another machine. ", room.Threads, room.MemoryGB)
	}
	return ""
}

func (h *Hub) claim(token, id string) (*Claim, error) {
	for _, c := range h.st.Claims {
		if c.ID == id && (token == "" || c.Token == token) {
			return c, nil
		}
	}
	return nil, notFound(fmt.Sprintf("no claim %q of yours", id))
}

// Renew makes an active claim last this long from now on, but not into quiet hours, and not on a
// machine that is unavailable.
func (h *Hub) Renew(token, id string, minutes int) (Claim, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.schedule()
	c, err := h.claim(token, id)
	if err != nil {
		return Claim{}, err
	}
	if c.State != ClaimActive {
		return *c, fmt.Errorf("the claim is %s (%s); stop what runs there, and make a new one if you need more", c.State, cmp.Or(c.Message, "its time was up"))
	}
	if minutes <= 0 {
		minutes = c.Minutes
	}
	minutes = min(minutes, int(maxClaim.Minutes()))
	// What is only announced goes on whatever the hub says
	if n := h.st.Nodes[c.Node]; n != nil && !c.Local {
		if why := h.unavailable(n); why != "" {
			return *c, fmt.Errorf("%s is unavailable (%s), so the claim can't be renewed; it still lasts until %s", c.Node, why, c.Expires.Format(time.RFC3339))
		}
	}
	expires := h.cfg.Now().UTC().Add(time.Duration(minutes) * time.Minute)
	if at := h.closesAt(c.Node); !c.Local && !at.IsZero() && expires.After(at) {
		// A claim from before the hours were set may last longer already
		if expires.After(c.Expires) {
			expires = c.Expires
		}
		if expires.Before(at) {
			expires = at
		}
	}
	c.Expires = expires
	return *c, h.save()
}

// Release ends a claim. An empty token is a person, who may end anyone's.
func (h *Hub) Release(token, id string) (Claim, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, err := h.claim(token, id)
	if err != nil {
		return Claim{}, err
	}
	if c.State == ClaimActive || c.State == ClaimQueued {
		c.State, c.Ended = ClaimReleased, h.cfg.Now().UTC()
		h.schedule()
	}
	return *c, h.save()
}

// WaitClaim returns once the claim can be used or is over, or ctx is done.
func (h *Hub) WaitClaim(ctx context.Context, token, id string) (Claim, error) {
	return wait(ctx, h, func() (Claim, bool, error) {
		c, err := h.claim(token, id)
		if err != nil {
			return Claim{}, true, err
		}
		l := h.login(c)
		return *c, c.State != ClaimQueued && (c.State != ClaimActive || c.Local || l.HostKey != "" || l.Error != ""), nil
	})
}

// wait calls look after every change until it says it's done.
func wait[T any](ctx context.Context, h *Hub, look func() (T, bool, error)) (T, error) {
	for {
		h.mu.Lock()
		v, done, err := look()
		changed := h.changed
		h.mu.Unlock()
		if done || err != nil {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, nil
		case <-changed:
		}
	}
}
