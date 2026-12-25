package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the hub's sandbox has none
	"unicode/utf8"
)

// Settings are what people set for a machine on the admin page.
type Settings struct {
	// Enabled overrides what the machine's config says (claimable), if set.
	Enabled *bool `json:"enabled,omitempty"`
	Quiet   Quiet `json:"quiet,omitzero"`
	// Description is what agents should know about the machine. SetDescription sets it, not SetNode.
	Description string `json:"description,omitempty"`
	// Reserve is unset until somebody changes it: see reserve. SetReserve sets it, not SetNode.
	Reserve *Reserve `json:"reserve,omitempty"`
}

// Reserve is what a machine keeps for its own services, which claims can't have.
type Reserve struct {
	Threads  int     `json:"threads"`
	MemoryGB float64 `json:"memory_gb"`
}

// Quiet is when a machine takes no claims, as someone sleeps next to it.
type Quiet struct {
	Zone  string  `json:"zone,omitempty" jsonschema:"time zone of the hours"`
	Hours []Hours `json:"hours,omitempty"`
}

// Hours last until the next day if To isn't after From.
type Hours struct {
	From string `json:"from" jsonschema:"HH:MM"`
	To   string `json:"to" jsonschema:"HH:MM"`
	// Days they start on, 0 is Sunday; every day if empty.
	Days []time.Weekday `json:"days,omitempty" jsonschema:"weekdays they start on, 0 is Sunday; every day if left out"`
}

func (q Quiet) check() error {
	if len(q.Hours) == 0 {
		return nil
	}
	if len(q.Hours) > 10 {
		return errors.New("at most 10 quiet hours")
	}
	if _, err := time.LoadLocation(q.Zone); err != nil || q.Zone == "" || q.Zone == "Local" {
		return fmt.Errorf("no time zone %q", q.Zone)
	}
	for _, h := range q.Hours {
		for _, t := range []string{h.From, h.To} {
			if _, err := time.Parse("15:04", t); err != nil {
				return fmt.Errorf("%q is not a time", t)
			}
		}
		if h.From == h.To {
			return errors.New("quiet hours can't end when they start; disable the machine instead")
		}
		for _, d := range h.Days {
			if d < time.Sunday || d > time.Saturday {
				return fmt.Errorf("no weekday %d", d)
			}
		}
	}
	return nil
}

type span struct{ from, to time.Time }

// spans are the quiet times around now and in the week after, in order and
// without overlaps.
func (q Quiet) spans(now time.Time) []span {
	zone, err := time.LoadLocation(q.Zone)
	if err != nil {
		return nil // can't be: check
	}
	var all []span
	y, m, d := now.In(zone).Date()
	for day := d - 2; day <= d+9; day++ {
		weekday := time.Date(y, m, day, 12, 0, 0, 0, zone).Weekday()
		for _, h := range q.Hours {
			if len(h.Days) > 0 && !slices.Contains(h.Days, weekday) {
				continue
			}
			from, _ := time.Parse("15:04", h.From)
			to, _ := time.Parse("15:04", h.To)
			end := day
			if !to.After(from) {
				end++
			}
			all = append(all, span{
				time.Date(y, m, day, from.Hour(), from.Minute(), 0, 0, zone),
				time.Date(y, m, end, to.Hour(), to.Minute(), 0, 0, zone),
			})
		}
	}
	slices.SortFunc(all, func(a, b span) int { return a.from.Compare(b.from) })
	var out []span
	for _, s := range all {
		if n := len(out); n > 0 && !s.from.After(out[n-1].to) {
			if s.to.After(out[n-1].to) {
				out[n-1].to = s.to
			}
		} else {
			out = append(out, s)
		}
	}
	return out
}

// at tells whether it's quiet now, and when that changes; zero if it doesn't.
func (q Quiet) at(now time.Time) (quiet bool, until time.Time) {
	for _, s := range q.spans(now) {
		if now.Before(s.from) {
			return false, s.from.UTC()
		}
		if now.Before(s.to) {
			return true, s.to.UTC()
		}
	}
	return false, time.Time{}
}

// longest is the most time there is between quiet hours, 0 if there is no limit.
func (q Quiet) longest(now time.Time) time.Duration {
	if len(q.Hours) == 0 {
		return 0
	}
	most := time.Nanosecond // always quiet
	spans := q.spans(now)
	for i := 1; i < len(spans); i++ {
		most = max(most, spans[i].from.Sub(spans[i-1].to))
	}
	return most
}

func (h *Hub) settings(node string) Settings {
	if s := h.st.Settings[node]; s != nil {
		return *s
	}
	return Settings{}
}

// description is what people wrote about a machine, or else what it was rented for.
func (h *Hub) description(n *Node) string {
	if d := h.settings(n.Report.Hostname).Description; d != "" {
		return d
	}
	if r := h.rental(n.Rental); r != nil {
		return "rented for: " + r.Reason
	}
	return ""
}

// reserve is what people set for a machine. Until then, ours keep a quarter, up to 2
// threads and 8 GB, and rented servers nothing, as there is nothing else on them.
func (h *Hub) reserve(n *Node) Reserve {
	if r := h.settings(n.Report.Hostname).Reserve; r != nil {
		return *r
	}
	if n.Rental != "" {
		return Reserve{}
	}
	return Reserve{Threads: min(2, n.Report.CPU.Threads/4), MemoryGB: min(8, math.Floor(n.Report.Memory.TotalGB/4))}
}

func (h *Hub) enabled(n *Node) bool {
	if n.Report.Meta.Logins == 0 {
		return false // work without one would have no limits
	}
	claimable := n.Report.Meta.Claimable
	s := h.settings(n.Report.Hostname)
	if s.Enabled == nil {
		return claimable
	}
	// A rented server isn't claimable while it is being set up or deleted
	return *s.Enabled && (claimable || n.Rental == "")
}

// closed says why a machine takes no claims now, "" if it does.
func (h *Hub) closed(n *Node) string {
	if n.Report.Meta.Logins == 0 {
		return "it makes no logins for claims, so nobody can work there"
	}
	if !h.enabled(n) {
		return "disabled"
	}
	if quiet, until := h.settings(n.Report.Hostname).Quiet.at(h.cfg.Now()); quiet {
		return "quiet hours until " + until.Format(time.RFC3339)
	}
	return ""
}

// closesAt is when the next quiet hours start, zero if there are none.
func (h *Hub) closesAt(node string) time.Time {
	if quiet, until := h.settings(node).Quiet.at(h.cfg.Now()); !quiet {
		return until
	}
	return time.Time{}
}

// SetNode is a person's say about a machine. Claims that are on it already stay.
func (h *Hub) SetNode(name string, s Settings) error {
	if err := s.Quiet.check(); err != nil {
		return err
	}
	if len(s.Quiet.Hours) == 0 {
		s.Quiet = Quiet{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.st.Nodes[name] == nil {
		return errors.New("no such machine")
	}
	old := h.settings(name)
	s.Description, s.Reserve = old.Description, old.Reserve
	h.st.Settings[name] = &s
	h.schedule()
	return h.save()
}

// SetDescription changes what agents get to read about a machine.
func (h *Hub) SetDescription(name, text string) error {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > 1000 {
		return errors.New("a description can have up to 1000 characters")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.st.Nodes[name] == nil {
		return errors.New("no such machine")
	}
	s := h.settings(name)
	s.Description = text
	h.st.Settings[name] = &s
	return h.save()
}

// SetReserve changes what claims can't have of a machine. Those that are on it stay.
func (h *Hub) SetReserve(name string, r Reserve) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.st.Nodes[name]
	if n == nil {
		return errors.New("no such machine")
	}
	if threads := n.Report.CPU.Threads; r.Threads < 0 || r.Threads > threads {
		return fmt.Errorf("%s can keep between 0 and %d threads", name, threads)
	}
	if total := n.Report.Memory.TotalGB; r.MemoryGB < 0 || r.MemoryGB > total {
		return fmt.Errorf("%s can keep between 0 and %g GB of memory", name, total)
	}
	s := h.settings(name)
	s.Reserve = &r
	h.st.Settings[name] = &s
	h.schedule()
	return h.save()
}

// lostReserves are what our NixOS hosts had in their config. One that is updated before
// the hub no longer reports it, and the old hub then keeps zeros.
var lostReserves = map[string]Reserve{
	"bengalfox": {Threads: 16, MemoryGB: 128},
	"capefox":   {Threads: 2, MemoryGB: 8},
	"fennec":    {Threads: 8, MemoryGB: 24},
	"icefox":    {Threads: 8, MemoryGB: 27},
	"islandfox": {Threads: 6, MemoryGB: 64},
}

// adoptMeta keeps the descriptions and reserves from when machines reported their own,
// which a state file from then has in their last reports. The next save drops them there.
func (h *Hub) adoptMeta(state []byte) error {
	var old struct {
		Nodes map[string]struct {
			Report struct {
				Meta struct {
					Description     string   `json:"description"`
					ReserveThreads  *int     `json:"reserve_threads"`
					ReserveMemoryGB *float64 `json:"reserve_memory_gb"`
				} `json:"meta"`
			} `json:"report"`
			Rental string `json:"rental"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(state, &old); err != nil {
		return err
	}
	for name, n := range old.Nodes {
		if n.Rental != "" {
			continue
		}
		s, m := h.settings(name), n.Report.Meta
		if s.Description == "" {
			s.Description = m.Description
		}
		if s.Reserve == nil && m.ReserveThreads != nil && m.ReserveMemoryGB != nil {
			r := Reserve{Threads: *m.ReserveThreads, MemoryGB: *m.ReserveMemoryGB}
			if lost, ok := lostReserves[name]; ok && r == (Reserve{}) {
				r = lost
			}
			s.Reserve = &r
		}
		if s.Description != "" || s.Reserve != nil {
			h.st.Settings[name] = &s
		}
	}
	return nil
}

// DeleteNode forgets a machine, with its own token, settings and claims. The token our
// machines share would bring it back with the next report, so one that uses that has
// to be off.
func (h *Hub) DeleteNode(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.st.Nodes[name]
	switch {
	case n == nil:
		return errors.New("no such machine")
	case n.Rental != "":
		return errors.New("it is a rented server: delete that instead")
	case h.online(n) && !h.hasMachineToken(name):
		return errors.New("it still reports, with the token our machines share, so it would come back: stop foxcompute-agent there, and try again a minute later")
	}
	for _, c := range h.claimsOn(name) {
		c.State, c.Ended, c.Message = ClaimExpired, h.cfg.Now().UTC(), name+" was deleted"
	}
	delete(h.st.Nodes, name)
	delete(h.st.Settings, name)
	for id, t := range h.st.MachineTokens {
		if t.Name == name {
			delete(h.st.MachineTokens, id)
		}
	}
	return h.save()
}

// endLost ends claims whose login is gone or about to be: the machine makes none
// any more, or is a rented server that is being deleted. Claims on a machine that
// is disabled or in quiet hours go on until they end; a person can end them.
func (h *Hub) endLost(now time.Time) (changed bool) {
	for _, c := range h.st.Claims {
		n := h.st.Nodes[c.Node]
		if c.State != ClaimActive || n == nil {
			continue
		}
		if m := n.Report.Meta; m.Logins == 0 || (n.Rental != "" && !m.Claimable) {
			c.State, c.Ended, c.Message, changed = ClaimExpired, now, c.Node+": "+h.closed(n), true
		}
	}
	return changed
}
