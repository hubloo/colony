package guard

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"mvdan.cc/sh/v3/expand"
)

// A pending redirect switched off lets what it matches run as usual, and the instructions of the
// agents do not name it. The test switches the table of the package, so it runs alone.
func TestAPendingRedirectSwitchedOffLetsItRun(t *testing.T) {
	saved := pendings
	t.Cleanup(func() { pendings = saved })
	pendings = make([]pending, len(saved))
	for i, p := range saved {
		p.on = false
		pendings[i] = p
	}
	c := Context{Root: "/srv/colony", Dir: "/srv/colony/repos/golang/go/envs/fix-vet"}

	device := Check("xcrun simctl boot x", c)
	server := Check("pnpm dev", c)

	assert.True(t, device.Allowed)
	assert.True(t, server.Allowed)
	assert.NotContains(t, Instructions(), "simctl")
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
