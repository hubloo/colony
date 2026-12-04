package strays_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/run/runtest"
	"github.com/hubloo/colony/internal/strays"
)

func TestTheMarksKeepTheContractOfTheStraysOfARun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runtest.Strays(t, func(*testing.T) run.Strays { return strays.NewMarks(root) }, func(t *testing.T, marker string) <-chan struct{} {
		t.Helper()
		return sleeper(t, marker, nil)
	})
	assert.True(t, strings.HasPrefix(strays.NewMarks(root).Marker(), strays.Scope(root)), "a mark of the root")
}
