package env_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
)

func TestTheEnvironmentsMadeAndRemovedAreTold(t *testing.T) {
	m, _ := newManager(t)
	var created, removed []string
	m.Created = func(rec env.Record) { created = append(created, rec.Name+" "+rec.State) }
	m.Removed = func(rec env.Record) { removed = append(removed, rec.Name) }

	_, err := m.New(t.Context(), env.Request{Name: "fix-login", Repo: repo})
	require.NoError(t, err)
	_, err = m.New(t.Context(), env.Request{Name: "fix-login", Repo: repo})
	require.ErrorIs(t, err, env.ErrEnvExists)
	require.NoError(t, m.Remove(t.Context(), "fix-login", false))

	assert.Equal(t, []string{"fix-login ready"}, created, "a refused one is not told")
	assert.Equal(t, []string{"fix-login"}, removed)
}
