package mtasts

import "time"

type Policy struct {
	ID      string          `json:"id"`
	Domain  string          `json:"domain"`
	Version string          `json:"version"`
	Mode    string          `json:"mode"`
	Expires time.Time       `json:"expires"`
	MX      map[string]bool `json:"mx"`
}

func (p *Policy) IsEnforced() bool {
	if p == nil {
		return false
	}
	return p.Mode == "enforce"
}

func (p *Policy) IsRequired() bool {
	return requiredDomainsMap[p.Domain]
}
