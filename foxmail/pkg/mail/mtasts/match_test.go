package mtasts_test

import (
	"testing"

	"github.com/FoxDenHome/core/foxmail/pkg/mail/mtasts"
	"github.com/stretchr/testify/assert"
)

func TestIsAllowed(t *testing.T) {
	dummyPolicy := &mtasts.Policy{
		Mode: "enforce",
		MX: map[string]bool{
			"test.com":      true,
			"*.example.com": true,
		},
	}

	assert.Equal(t, true, dummyPolicy.IsAllowed("test.com"))
	assert.Equal(t, false, dummyPolicy.IsAllowed("xx.test.com"))
	assert.Equal(t, false, dummyPolicy.IsAllowed("example.com"))
	assert.Equal(t, true, dummyPolicy.IsAllowed("xx.example.com"))
	assert.Equal(t, false, dummyPolicy.IsAllowed("xx.xx.example.com"))
}
