package mtasts

import (
	"fmt"
	"strings"
)

func (p *Policy) IsAllowed(mx string) bool {
	if !p.IsEnforced() {
		return true
	}

	mx = strings.ToLower(mx)
	if p.MX[mx] {
		return true
	}

	mxSpl := strings.SplitN(mx, ".", 2)
	if len(mxSpl) == 2 && p.MX[fmt.Sprintf("*.%s", mxSpl[1])] {
		return true
	}

	return false
}
