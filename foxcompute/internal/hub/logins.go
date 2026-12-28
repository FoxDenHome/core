package hub

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

// The same as internal/logins takes, which refuses anything else
var publicKey = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/]+={0,2}$`)

// plainKey is a public key without its comment, "" if it isn't one. Options
// before it aren't taken either.
func plainKey(s string) string {
	f := strings.Fields(s)
	if len(f) < 2 || strings.ContainsAny(strings.TrimSpace(s), "\r\n") {
		return ""
	}
	if s = f[0] + " " + f[1]; !publicKey.MatchString(s) {
		return ""
	}
	return s
}

// RefreshKeys gets the keys that can log in to all claims.
func (h *Hub) RefreshKeys() {
	if h.cfg.SSHKeys == nil {
		return
	}
	all, err := h.cfg.SSHKeys()
	if err != nil {
		slog.Error("getting the SSH keys", "err", err)
		return
	}
	keys := []string{}
	for _, k := range all {
		if k = plainKey(k); k != "" {
			keys = append(keys, k)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(keys, h.st.Keys) {
		h.st.Keys = keys
		h.saveOrLog()
	}
}

// freeSlot is the lowest login of a machine no claim has, 0 if there's none.
func (h *Hub) freeSlot(n *Node) int {
	on := h.claimsOn(n.Report.Hostname)
	for slot := 1; slot <= n.Report.Meta.Logins; slot++ {
		if !slices.ContainsFunc(on, func(c *Claim) bool { return c.Slot == slot }) {
			return slot
		}
	}
	return 0
}

// Limits of claims that don't set any, as a multiple of what they request.
const (
	defaultLimitThreads = 1.5
	defaultLimitMemory  = 1.25
)

func (w Want) withLimits() Want {
	if w.LimitThreads == 0 {
		w.LimitThreads = float64(w.Threads) * defaultLimitThreads
	}
	if w.LimitMemoryGB == 0 {
		w.LimitMemoryGB = w.MemoryGB * defaultLimitMemory
	}
	return w
}

// offeredMB is the memory all claims on a machine can have together: never less than
// they requested, which may be from before someone raised the reserve. What is announced
// for work outside of them isn't theirs.
func (h *Hub) offeredMB(n *Node) int {
	requested, offered := 0, int(h.offers(n).MemoryGB*1024)
	for _, c := range h.claimsOn(n.Report.Hostname) {
		if c.Local {
			offered -= memoryMB(c)
		} else {
			requested += memoryMB(c)
		}
	}
	return max(requested, offered)
}

// memoryLimitMB is what a claim may use: its limit, but nothing that others
// requested. What nobody did can be in the limits of several claims. If they all
// want it at once, the machine kills what is beyond its request first.
func (h *Hub) memoryLimitMB(n *Node, c *Claim) int {
	left := h.offeredMB(n)
	for _, other := range h.loginsOn(n.Report.Hostname) {
		if other.ID != c.ID {
			left -= memoryMB(other)
		}
	}
	return max(memoryMB(c), int(min(c.Want.withLimits().LimitMemoryGB*1024, float64(left))))
}

// threadLimit is how many threads a claim may use while they are idle.
func threadLimit(n *Node, c *Claim) float64 {
	return max(float64(c.Want.Threads), min(c.Want.withLimits().LimitThreads, float64(n.Report.CPU.Threads)))
}

// oomScoreAdjust makes up for what a claim requested. The kernel adds the share of
// the memory a process uses to it, so whoever is beyond its request by most comes
// out on top. Never below 500, to stay ahead of the machine's own services.
func (h *Hub) oomScoreAdjust(n *Node, c *Claim) int {
	return max(500, 1000-1000*memoryMB(c)/max(1, h.offeredMB(n)))
}

func memoryMB(c *Claim) int { return int(math.Ceil(c.Want.MemoryGB * 1024)) }

// login is what the machine says about a claim's login.
func (h *Hub) login(c *Claim) report.Login {
	if n := h.st.Nodes[c.Node]; n != nil {
		for _, l := range n.Report.Logins {
			if l.Claim == c.ID {
				if c.Want.Untrusted && l.HostKey != "" && !l.Untrusted {
					return report.Login{Claim: c.ID, Error: "the machine didn't keep it off its network"}
				}
				return l
			}
		}
	}
	return report.Login{}
}

// awakeStep is how often a machine that is available is told anew to stay awake, each time
// for one to two of it. So it may sleep soon after the hub is gone, but not when it restarts.
const awakeStep = 5 * time.Minute

// openUntil is until when a machine must stay awake to take claims, zero if it is
// unavailable. It only changes every awakeStep, as every change is a new order.
func (h *Hub) openUntil(n *Node) time.Time {
	if h.unavailable(n) != "" {
		return time.Time{}
	}
	until := h.cfg.Now().UTC().Truncate(awakeStep).Add(2 * awakeStep)
	if at := h.closesAt(n.Report.Hostname); !at.IsZero() && at.Before(until) {
		return at
	}
	return until
}

// Orders are the logins a machine has to have. It returns once
// they aren't those with the hash any more, or ctx is done.
func (h *Hub) Orders(ctx context.Context, secret, node, hash string) (report.Orders, error) {
	return wait(ctx, h, func() (report.Orders, bool, error) {
		rented := ""
		if ours, _, err := h.checkOurs(secret, node); err != nil {
			return report.Orders{}, true, err
		} else if !ours {
			// A rented server's token only gets its own, whatever it says it is
			r := h.rentalOf(secret)
			if r == nil {
				return report.Orders{}, true, errAuth
			}
			node, rented = r.Name, r.ID
		}
		n := h.st.Nodes[node]
		if n == nil || n.Rental != rented {
			// Not an empty list, which would end what runs there
			return report.Orders{}, true, errors.New("no such machine; it has to report first")
		}
		o := report.Orders{MemoryMB: h.offeredMB(n), AwakeUntil: h.openUntil(n), Claims: []report.Order{}}
		for _, c := range h.claimsOn(node) {
			if c.Expires.After(o.AwakeUntil) {
				o.AwakeUntil = c.Expires
			}
		}
		for _, c := range h.loginsOn(node) {
			if c.Slot == 0 {
				continue
			}
			keys := slices.Clone(h.st.Keys)
			if c.SSHKey != "" && !slices.Contains(keys, c.SSHKey) {
				keys = append(keys, c.SSHKey)
			}
			limit := h.memoryLimitMB(n, c)
			o.Claims = append(o.Claims, report.Order{
				Claim: c.ID, Slot: c.Slot, Threads: c.Want.Threads, MemoryMB: memoryMB(c),
				MemoryMaxMB: min(limit, 2*memoryMB(c)), MemoryLimitMB: limit,
				CPULimitPercent: int(threadLimit(n, c) * 100), OOMScoreAdjust: h.oomScoreAdjust(n, c),
				GPU: c.Want.GPU, Untrusted: c.Want.Untrusted, Expires: c.Expires, Keys: keys,
			})
		}
		slices.SortFunc(o.Claims, func(a, b report.Order) int { return cmp.Compare(a.Slot, b.Slot) })
		b, err := json.Marshal(o) // the hash is still empty
		if err != nil {
			return o, true, err
		}
		sum := sha256.Sum256(b)
		o.Hash = hex.EncodeToString(sum[:8])
		return o, o.Hash != hash, nil
	})
}
