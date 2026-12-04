// Package agenthooktest is the contract every implementation of agenthook.Agent passes: its hook
// installs once in the settings of the scope it is given, and comes out again, leaving the other
// scope alone; it fails on a request it cannot read, and answers both verdicts.
package agenthooktest

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/agenthook"
	"github.com/hubloo/colony/internal/guard"
)

// Run runs the contract against the agents newAgent makes, each in folders of its own.
func Run(t *testing.T, newAgent agenthook.New) {
	t.Helper()
	setup := func(t *testing.T) (agenthook.Agent, agenthook.Folders) {
		t.Helper()
		folders := agenthook.Folders{Home: t.TempDir(), Project: t.TempDir()}
		return newAgent(folders), folders
	}

	t.Run("it has a name", func(t *testing.T) {
		agent, _ := setup(t)

		assert.NotEmpty(t, agent.Name())
		assert.NotContains(t, agent.Name(), " ")
	})

	t.Run("installing twice installs once", func(t *testing.T) {
		agent, folders := setup(t)

		first, err := agent.Install(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)
		second, err := agent.Install(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)

		assert.True(t, first.Changed)
		assert.False(t, second.Changed)
		assert.Equal(t, first.File, second.File)
		assert.True(t, strings.HasPrefix(first.File, folders.Home), "%s is not under the home folder", first.File)
		assert.FileExists(t, first.File)
	})

	t.Run("the project scope writes in the project", func(t *testing.T) {
		agent, folders := setup(t)

		change, err := agent.Install(t.Context(), agenthook.ScopeProject)

		require.NoError(t, err)
		assert.True(t, change.Changed)
		assert.True(t, strings.HasPrefix(change.File, folders.Project), "%s is not in the project", change.File)
	})

	t.Run("uninstalling removes it once", func(t *testing.T) {
		agent, _ := setup(t)
		_, err := agent.Install(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)

		first, err := agent.Uninstall(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)
		second, err := agent.Uninstall(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)
		again, err := agent.Install(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)

		assert.True(t, first.Changed)
		assert.False(t, second.Changed)
		assert.True(t, again.Changed, "the hook is still there after it was removed")
	})

	t.Run("uninstalling what is not there writes nothing", func(t *testing.T) {
		agent, folders := setup(t)

		change, err := agent.Uninstall(t.Context(), agenthook.ScopeUser)

		require.NoError(t, err)
		assert.False(t, change.Changed)
		entries, err := os.ReadDir(folders.Home)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("the scopes are apart", func(t *testing.T) {
		agent, _ := setup(t)
		_, err := agent.Install(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)

		project, err := agent.Uninstall(t.Context(), agenthook.ScopeProject)
		require.NoError(t, err)
		user, err := agent.Install(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)

		assert.False(t, project.Changed)
		assert.False(t, user.Changed)
	})

	t.Run("an unknown scope is refused", func(t *testing.T) {
		agent, _ := setup(t)

		_, installErr := agent.Install(t.Context(), agenthook.Scope("system"))
		_, uninstallErr := agent.Uninstall(t.Context(), agenthook.Scope("system"))

		require.ErrorIs(t, installErr, agenthook.ErrUnknownScope)
		require.ErrorIs(t, uninstallErr, agenthook.ErrUnknownScope)
	})

	t.Run("settings it cannot read are left alone", func(t *testing.T) {
		agent, _ := setup(t)
		change, err := agent.Install(t.Context(), agenthook.ScopeUser)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(change.File, []byte("{ not settings"), 0o600))

		_, err = agent.Install(t.Context(), agenthook.ScopeUser)

		require.Error(t, err)
		data, readErr := os.ReadFile(filepath.Clean(change.File))
		require.NoError(t, readErr)
		assert.Equal(t, "{ not settings", string(data))
	})

	t.Run("a request it cannot read fails", func(t *testing.T) {
		agent, _ := setup(t)

		_, _, err := agent.Request(t.Context(), strings.NewReader("not a request"))

		require.Error(t, err)
	})

	t.Run("a refusal is answered with its message", func(t *testing.T) {
		agent, _ := setup(t)
		var out bytes.Buffer

		err := agent.Answer(t.Context(), &out, guard.Verdict{Rule: guard.RuleHeavyTool, Message: "make runs in the queue → colony build"})

		require.NoError(t, err)
		assert.Contains(t, out.String(), "make runs in the queue → colony build")
	})

	t.Run("an allowed command is answered", func(t *testing.T) {
		agent, _ := setup(t)

		err := agent.Answer(t.Context(), &bytes.Buffer{}, guard.Verdict{Allowed: true})

		require.NoError(t, err)
	})
}
