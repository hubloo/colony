// Package userenvtest is the contract every userenv.Environment passes.
package userenvtest

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/userenv"
)

// Run runs the contract against the Environment newEnvironment returns, for a user whose
// environment holds PATH.
func Run(t *testing.T, newEnvironment func(t *testing.T) userenv.Environment) {
	t.Helper()

	t.Run("gives entries of the form KEY=value with a PATH", func(t *testing.T) {
		env := newEnvironment(t).Environ(t.Context())
		require.NotEmpty(t, env)
		path := false
		for _, entry := range env {
			key, _, ok := strings.Cut(entry, "=")
			assert.True(t, ok && key != "", "%q is an entry KEY=value", entry)
			path = path || key == "PATH"
		}
		assert.True(t, path, "the environment holds a PATH")
	})

	t.Run("answers a caller that cannot wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.NotEmpty(t, newEnvironment(t).Environ(ctx), "never empty")
	})
}
