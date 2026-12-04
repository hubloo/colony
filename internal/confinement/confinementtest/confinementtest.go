// Package confinementtest is the contract every confinement.Confinement passes.
package confinementtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/confinement"
)

// Run runs the contract against the Confinement newConfinement returns.
func Run(t *testing.T, newConfinement func(t *testing.T) confinement.Confinement) {
	t.Helper()

	t.Run("a wrapped command runs in its worktree with its variables and gives its exit code", func(t *testing.T) {
		c := newConfinement(t)
		worktree := t.TempDir()
		scope := confinement.Scope{Env: "env_1", Repo: "acme/api", Worktree: worktree}
		argv := []string{"/bin/sh", "-c", `pwd -P; printf '%s\n' "$COLONY_CONTRACT" > out.txt; exit 3`}
		wrapped, err := c.Wrap(t.Context(), scope, argv)
		require.NoError(t, err)
		require.NotEmpty(t, wrapped)
		assert.Equal(t, []string{"/bin/sh", "-c", argv[2]}, argv, "the line it was given is left as it is")

		cmd := exec.CommandContext(t.Context(), wrapped[0], wrapped[1:]...) //nolint:gosec // the command of the contract
		cmd.Dir = worktree
		cmd.Env = []string{"PATH=/usr/bin:/bin", "COLONY_CONTRACT=given"}
		out, err := cmd.Output()
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, "the command fails")
		assert.Equal(t, 3, exit.ExitCode())
		resolved, err := filepath.EvalSymlinks(worktree)
		require.NoError(t, err)
		assert.Equal(t, resolved+"\n", string(out))
		written, err := os.ReadFile(filepath.Join(worktree, "out.txt")) //nolint:gosec // the file of the contract
		require.NoError(t, err, "it writes its worktree")
		assert.Equal(t, "given\n", string(written))
	})

	t.Run("a trusted command runs too", func(t *testing.T) {
		c := newConfinement(t)
		worktree := t.TempDir()
		wrapped, err := c.Wrap(t.Context(), confinement.Scope{Env: "base", Repo: "acme/api", Worktree: worktree, Trusted: true},
			[]string{"/usr/bin/true"})
		require.NoError(t, err)
		cmd := exec.CommandContext(t.Context(), wrapped[0], wrapped[1:]...) //nolint:gosec // the command of the contract
		cmd.Dir = worktree
		require.NoError(t, cmd.Run())
	})
}
