package mtasts

import (
	"bufio"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
)

func FetchPolicy(domain string) (*Policy, error) {
	resp, err := http.Get(fmt.Sprintf("https://mta-sts.%s/.well-known/mta-sts.txt", domain))
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(resp.Header.Get("content-type"), "text/plain") {
		return nil, errors.New("mta-sts policy not text/plain")
	}

	maxTtl := config.Get().Sender.MtaSts.MaxTTL

	policy := &Policy{
		MX:     make(map[string]bool),
		Domain: domain,
	}
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		spl := strings.SplitN(scanner.Text(), ":", 2)
		if len(spl) != 2 {
			continue
		}

		val := strings.TrimSpace(spl[1])
		switch strings.ToLower(strings.TrimSpace(spl[0])) {
		case "version":
			if val != "STSv1" {
				return nil, fmt.Errorf("unknown MTA-STS policy version [%s]", val)
			}
			if policy.Version != "" {
				return nil, errors.New("duplicate version field")
			}
			policy.Version = val
		case "mode":
			if policy.Mode != "" {
				return nil, errors.New("duplicate mode field")
			}
			modeStr := strings.ToLower(val)
			if modeStr != "enforce" && modeStr != "testing" && modeStr != "none" {
				return nil, fmt.Errorf("unknown MTA-STS policy mode [%s]", modeStr)
			}
			policy.Mode = modeStr
		case "max_age":
			maxAge, maxAgeErr := strconv.Atoi(val)
			if maxAgeErr != nil {
				return nil, fmt.Errorf("invalid MTA-STS max_age [%s]: %w", val, maxAgeErr)
			}

			ttl := time.Second * time.Duration(maxAge)
			if ttl > maxTtl {
				ttl = maxTtl
			}
			policy.Expires = time.Now().Add(ttl)
		case "mx":
			policy.MX[strings.ToLower(val)] = true
		}
	}

	if policy.Version == "" {
		return nil, errors.New("missing version field")
	}
	if policy.Mode == "" {
		return nil, errors.New("missing mode field")
	}
	if policy.Expires.IsZero() {
		return nil, errors.New("missing max_age field")
	}

	return policy, nil
}
