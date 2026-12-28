package mtasts

import (
	"net"
	"testing"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupLookup(t *testing.T, records []string, lookupErr error) {
	t.Helper()

	oldLookup, oldCache, oldDir := lookupTXT, policyCache, cachePersistDir
	t.Cleanup(func() {
		lookupTXT, policyCache, cachePersistDir = oldLookup, oldCache, oldDir
	})

	cache, err := lru.New[string, *Policy](16)
	require.NoError(t, err)
	policyCache = cache
	cachePersistDir = t.TempDir()
	lookupTXT = func(name string) ([]string, error) {
		assert.Equal(t, "_mta-sts.example.com.", name)
		return records, lookupErr
	}
}

func TestGetPolicyWithoutRecord(t *testing.T) {
	notFound := &net.DNSError{Err: "no such host", IsNotFound: true}

	t.Run("not found", func(t *testing.T) {
		setupLookup(t, nil, notFound)
		policy, err := getPolicy("example.com")
		require.NoError(t, err)
		assert.Nil(t, policy)
		assert.True(t, policy.IsAllowed("mx.example.com"))
	})

	t.Run("unrelated record", func(t *testing.T) {
		setupLookup(t, []string{"v=spf1 -all"}, nil)
		policy, err := getPolicy("example.com")
		require.NoError(t, err)
		assert.Nil(t, policy)
	})

	t.Run("cached policy", func(t *testing.T) {
		setupLookup(t, nil, notFound)
		cached := &Policy{Domain: "example.com", Mode: "enforce", Expires: time.Now().Add(time.Hour)}
		policyCache.Add("example.com", cached)
		policy, err := getPolicy("example.com")
		require.NoError(t, err)
		assert.Same(t, cached, policy)
	})

	t.Run("expired cached policy", func(t *testing.T) {
		setupLookup(t, nil, notFound)
		policyCache.Add("example.com", &Policy{Domain: "example.com", Mode: "enforce", Expires: time.Now().Add(-time.Hour)})
		policy, err := getPolicy("example.com")
		require.NoError(t, err)
		assert.Nil(t, policy)
	})
}

func TestGetPolicyLookupFailure(t *testing.T) {
	lookupErr := &net.DNSError{Err: "server misbehaving", IsTemporary: true}
	setupLookup(t, nil, lookupErr)
	_, err := getPolicy("example.com")
	assert.ErrorIs(t, err, lookupErr)
}
