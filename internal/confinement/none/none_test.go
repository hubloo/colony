package none_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/confinement"
	"github.com/hubloo/colony/internal/confinement/confinementtest"
	"github.com/hubloo/colony/internal/confinement/none"
)

func TestTheContractOfAConfinement(t *testing.T) {
	t.Parallel()
	confinementtest.Run(t, func(*testing.T) confinement.Confinement { return none.New() })
}

func TestNothingWrapsTheCommandsNorSandboxesThem(t *testing.T) {
	t.Parallel()
	c := none.New()
	argv := []string{"/bin/bash", "-c", "true"}
	wrapped, err := c.Wrap(t.Context(), confinement.Scope{}, argv)
	require.NoError(t, err)
	assert.Equal(t, argv, wrapped)
	wrapped[0] = "changed"
	assert.Equal(t, "/bin/bash", argv[0], "the line given is not shared")
	assert.False(t, c.Sandboxed(), "the tools keep their own sandboxes")
}
