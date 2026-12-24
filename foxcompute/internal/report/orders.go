package report

import "time"

// Order is a claim the machine has to provide a login for.
type Order struct {
	Claim    string `json:"claim"`
	Slot     int    `json:"slot"` // which of the machine's logins, from 1
	Threads  int    `json:"threads"`
	MemoryMB int    `json:"memory_mb"`
	// MemoryMaxMB is what it may use while no other claim needs it, at least MemoryMB
	MemoryMaxMB int       `json:"memory_max_mb,omitempty"`
	GPU         bool      `json:"gpu,omitempty"`
	Expires     time.Time `json:"expires"`
	Keys        []string  `json:"keys"` // SSH public keys that may log in
}

// Orders are all of a machine's. Claims that aren't in there are over.
type Orders struct {
	Hash   string  `json:"hash"`
	Claims []Order `json:"claims"`
}

// Login is what became of an Order.
type Login struct {
	Claim   string `json:"claim"`
	HostKey string `json:"host_key,omitempty"` // set once one can log in
	Error   string `json:"error,omitempty"`
}
