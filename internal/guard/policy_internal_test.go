package guard

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"mvdan.cc/sh/v3/expand"
)

// A pending redirect switched on refuses what it matches, with what to run instead. The test
// switches the table of the package, so it runs alone.
func TestAPendingRedirectSwitchedOnRefuses(t *testing.T) {
	saved := pendings
	t.Cleanup(func() { pendings = saved })
	pendings = make([]pending, len(saved))
	for i, p := range saved {
		p.on = true
		pendings[i] = p
	}
	c := Context{Root: "/srv/colony", Dir: "/srv/colony/repos/golang/go/envs/fix-vet"}

	device := Check("xcrun simctl boot x", c)
	server := Check("pnpm dev", c)

	assert.Equal(t, RuleDevice, device.Rule)
	assert.Equal(t, []string{"colony device"}, device.Instead)
	assert.Equal(t, RuleDevServer, server.Rule)
	assert.Equal(t, []string{"colony start"}, server.Instead)
}

func TestAWordTooOddForTheShellIsUnknown(t *testing.T) {
	t.Parallel()
	j := newJudge(Context{})

	_, ok := j.fields(nil)
	_, literal := j.literal(nil, 0)
	_, document := j.lineText(nil, expand.Document)

	assert.False(t, ok)
	assert.True(t, literal)
	assert.True(t, document)
}
