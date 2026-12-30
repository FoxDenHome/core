package report

import "time"

// Order is a claim the machine has to provide a login for.
type Order struct {
	Claim    string `json:"claim"`
	Slot     int    `json:"slot"` // which of the machine's logins, from 1
	Threads  int    `json:"threads"`
	MemoryMB int    `json:"memory_mb"`
	// MemoryMaxMB is MemoryLimitMB for a foxcompute-logins that doesn't know that one yet,
	// and refuses more than twice MemoryMB
	MemoryMaxMB int `json:"memory_max_mb,omitempty"`
	// MemoryLimitMB is what it may use while other claims don't need what they
	// requested, at least MemoryMB
	MemoryLimitMB int `json:"memory_limit_mb,omitempty"`
	// CPULimitPercent is what it may use while the CPU has it to spare; 100 is a thread
	CPULimitPercent int `json:"cpu_limit_percent,omitempty"`
	// OOMScoreAdjust is lower the more it requested, so that when claims run out of
	// memory together, those beyond their requests are killed first
	OOMScoreAdjust int  `json:"oom_score_adjust,omitempty"`
	GPU            bool `json:"gpu,omitempty"`
	// Untrusted keeps it off the host's network and the LAN
	Untrusted bool      `json:"untrusted,omitempty"`
	Expires   time.Time `json:"expires"`
	Keys      []string  `json:"keys"` // SSH public keys that may log in
}

// Orders are all of a machine's. Claims that aren't in there are over.
type Orders struct {
	Hash string `json:"hash"`
	// MemoryMB is what all claims together may use, whatever their limits are
	MemoryMB int `json:"memory_mb,omitempty"`
	// AwakeUntil is until when the machine must not sleep: until the last claim ends, also of
	// those that are only announced and so aren't in Claims, and while it is available for new
	// ones, a few minutes from now, which the hub keeps extending.
	AwakeUntil time.Time `json:"awake_until,omitzero"`
	Claims     []Order   `json:"claims"`
}

// Login is what became of an Order.
type Login struct {
	Claim   string `json:"claim"`
	HostKey string `json:"host_key,omitempty"` // set once one can log in
	Error   string `json:"error,omitempty"`
	// Untrusted confirms Order's. A foxcompute-logins that doesn't know it would make a
	// login like any other.
	Untrusted bool `json:"untrusted,omitempty"`
}

// Blocked is a file next to the status of foxcompute-logins that is there while the system doesn't let it make logins.
const Blocked = "blocked"
