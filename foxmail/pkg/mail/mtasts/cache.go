package mtasts

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
	lru "github.com/hashicorp/golang-lru/v2"
)

var (
	requiredDomainsMap map[string]bool
	cachePersistDir    string

	policyCache    *lru.Cache[string, *Policy]
	policyKeyDone  map[string]<-chan bool
	policyMainLock sync.Mutex

	lookupTXT = net.LookupTXT // replaced in tests
)

func initPolicyCache() error {
	policyMainLock.Lock()
	defer policyMainLock.Unlock()
	if policyCache != nil {
		return nil
	}

	cfg := config.Get().Sender.MtaSts
	if !cfg.Enable {
		return nil
	}

	cachePersistDir = path.Join(config.DataDir, "mta-sts", "cache")
	err := os.MkdirAll(cachePersistDir, 0o755)
	if err != nil {
		return nil
	}

	policyKeyDone = make(map[string]<-chan bool)

	requiredDomainsMap = make(map[string]bool)
	for _, dom := range cfg.RequiredFor {
		requiredDomainsMap[dom] = true
	}

	cacheSize := cfg.CacheSize
	if cacheSize < 1 {
		cacheSize = 1024
	}
	policyCache, err = lru.New[string, *Policy](cacheSize)
	if err != nil {
		return err
	}

	go func() {
		for {
			cleanupCache()
			time.Sleep(time.Minute * 5)
		}
	}()
	return nil
}

func GetPolicy(domain string) (*Policy, error) {
	err := initPolicyCache()
	if err != nil {
		return nil, err
	}

	for {
		policyMainLock.Lock()
		existingKeyDone, ok := policyKeyDone[domain]
		if !ok {
			break
		}
		policyMainLock.Unlock()
		<-existingKeyDone
	}
	managedKeyDone := make(chan bool)
	defer func() {
		policyMainLock.Lock()
		close(managedKeyDone)
		delete(policyKeyDone, domain)
		policyMainLock.Unlock()
	}()
	policyKeyDone[domain] = managedKeyDone
	policyMainLock.Unlock()

	policy, err := getPolicy(domain)
	if err != nil {
		return nil, err
	}
	if policy == nil {
		if requiredDomainsMap[domain] {
			return nil, fmt.Errorf("found no policy for %s, but required by config", domain)
		}
		return nil, nil
	}
	return policy, nil
}

func getPolicy(domain string) (*Policy, error) {
	policyTxt, err := lookupTXT(fmt.Sprintf("_mta-sts.%s.", domain)) // absolute, or the resolver also tries its search domains
	if err != nil {
		// Most domains don't have MTA-STS, so a missing record is no error.
		// Failed lookups (timeouts, SERVFAIL) still are.
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
			return nil, err
		}
	}

	validMtaSts := ""
	for _, txt := range policyTxt {
		if !strings.HasPrefix(txt, "v=STSv1;") {
			continue
		}
		if validMtaSts != "" {
			// RFC says ignore all if there's more than one
			return nil, nil
		}
		validMtaSts = txt
	}
	if validMtaSts == "" {
		// A cached policy stays valid until it expires, even without the record (RFC 8461, 3.1)
		return getCacheSafe(domain)
	}

	policyId := ""

	for _, field := range strings.Split(validMtaSts, ";") {
		spl := strings.SplitN(strings.TrimSpace(field), "=", 2)
		if len(spl) != 2 {
			continue
		}

		if spl[0] == "id" {
			policyId = spl[1]
		}
	}

	policy, err := getCacheSafe(domain)
	if err != nil {
		return nil, err
	}
	if policy != nil && (policyId == "" || policy.ID == policyId) {
		return policy, nil
	}

	policy, err = FetchPolicy(domain)
	if err != nil {
		return nil, err
	}
	if policy == nil {
		return nil, nil
	}
	policy.ID = policyId

	policyMainLock.Lock()
	defer policyMainLock.Unlock()

	policyCache.Add(domain, policy)
	fh, err := os.Create(cacheFile(domain))
	if err != nil {
		return nil, err
	}
	encoder := json.NewEncoder(fh)
	err = encoder.Encode(policy)
	_ = fh.Close()
	if err != nil {
		return nil, err
	}

	return policy, nil
}

func cacheFile(domain string) string {
	return path.Join(cachePersistDir, fmt.Sprintf("%s.json", domain))
}

func cacheRemove(domain string) {
	policyCache.Remove(domain)
	err := os.Remove(cacheFile(domain))
	if err != nil && !os.IsNotExist(err) {
		log.Printf("Could not remove mta-sts cache file for %s: %v", domain, err)
	}
}

func getCacheSafe(domain string) (*Policy, error) {
	policyMainLock.Lock()
	defer policyMainLock.Unlock()

	policy, ok := policyCache.Get(domain)
	if !ok {
		fh, err := os.Open(cacheFile(domain))
		if err == nil {
			decoder := json.NewDecoder(fh)
			var filePolicy Policy
			err = decoder.Decode(&filePolicy)
			_ = fh.Close()
			if err != nil {
				return nil, err
			}
			policy = &filePolicy
			policyCache.Add(domain, policy)
		} else if os.IsNotExist(err) {
			policy = nil
		} else {
			return nil, err
		}
	}

	if policy != nil && policy.Expires.After(time.Now()) {
		_ = os.Chtimes(cacheFile(domain), time.Now(), time.Now()) // So the cleanup worker can go burn old files
		return policy, nil
	}

	return nil, nil
}

func cleanupCache() {
	policyMainLock.Lock()
	defer policyMainLock.Unlock()

	maxTtl := config.Get().Sender.MtaSts.MaxTTL
	now := time.Now()

	// Go through LRU cache
	toRemove := make([]string, 0)
	for _, policy := range policyCache.Values() {
		if policy.Expires.Before(now) {
			toRemove = append(toRemove, policy.Domain)
		}
	}
	for _, domain := range toRemove {
		cacheRemove(domain)
	}

	// Go through filesystem remains
	files, err := os.ReadDir(cachePersistDir)
	if err != nil {
		log.Printf("Cleanup error on ReadDir: %v", err)
		return
	}
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		info, err := file.Info()
		if err != nil {
			log.Printf("Cleanup error on Info(%s): %v", file.Name(), err)
			continue
		}
		if time.Since(info.ModTime()) < maxTtl {
			continue
		}
		err = os.Remove(path.Join(cachePersistDir, file.Name()))
		if err != nil {
			log.Printf("Cleanup error on Remove(%s): %v", file.Name(), err)
		}
	}
}
