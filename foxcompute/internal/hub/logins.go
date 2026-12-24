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

// memoryBurst is how much more memory than claimed a claim may use, as a share of it.
const memoryBurst = 0.25

// memoryMax is what a claim may use in MB: a bit more than it reserved, but only
// of what no claim has. So all of them together never go beyond what the machine
// offers, and what one of them reserved is there for it, whatever the others do.
func (h *Hub) memoryMax(n *Node, c *Claim) int {
	offered, claimed := n.Report.Memory.TotalGB-n.Report.Meta.ReserveMemoryGB, 0.0
	for _, other := range h.claimsOn(n.Report.Hostname) {
		claimed += other.Want.MemoryGB
	}
	share := min(memoryBurst, max(0, offered/claimed-1))
	return max(memoryMB(c), int(c.Want.MemoryGB*(1+share)*1024))
}

func memoryMB(c *Claim) int { return int(math.Ceil(c.Want.MemoryGB * 1024)) }

// login is what the machine says about a claim's login.
func (h *Hub) login(c *Claim) report.Login {
	if n := h.st.Nodes[c.Node]; n != nil {
		for _, l := range n.Report.Logins {
			if l.Claim == c.ID {
				return l
			}
		}
	}
	return report.Login{}
}

// Orders are the logins a machine has to have. It returns once
// they aren't those with the hash any more, or ctx is done.
func (h *Hub) Orders(ctx context.Context, secret, node, hash string) (report.Orders, error) {
	ours := h.cfg.AgentToken != "" && hashOf(secret) == hashOf(h.cfg.AgentToken)
	return wait(ctx, h, func() (report.Orders, bool, error) {
		rented := ""
		if !ours {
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
		o := report.Orders{Claims: []report.Order{}}
		for _, c := range h.claimsOn(node) {
			if c.Slot == 0 {
				continue
			}
			keys := slices.Clone(h.st.Keys)
			if c.SSHKey != "" && !slices.Contains(keys, c.SSHKey) {
				keys = append(keys, c.SSHKey)
			}
			o.Claims = append(o.Claims, report.Order{
				Claim: c.ID, Slot: c.Slot, Threads: c.Want.Threads, MemoryMB: memoryMB(c), MemoryMaxMB: h.memoryMax(n, c),
				GPU: c.Want.GPU, Expires: c.Expires, Keys: keys,
			})
		}
		slices.SortFunc(o.Claims, func(a, b report.Order) int { return cmp.Compare(a.Slot, b.Slot) })
		b, err := json.Marshal(o.Claims)
		if err != nil {
			return o, true, err
		}
		sum := sha256.Sum256(b)
		o.Hash = hex.EncodeToString(sum[:8])
		return o, o.Hash != hash, nil
	})
}
