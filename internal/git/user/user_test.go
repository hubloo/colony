package user_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/git/user"
)

func TestTheIdentityOfTheUserSetsNothing(t *testing.T) {
	t.Parallel()
	settings, err := user.NewIdentity().Settings(t.Context(), "task_1")
	require.NoError(t, err)
	assert.Empty(t, settings, "git keeps the name, the email and the signing of the user")
}

func TestTheCredentialsOfTheUserAddNothing(t *testing.T) {
	t.Parallel()
	environ, err := user.NewCredentials().Environ(t.Context(), "https://github.com/acme/shop.git")
	require.NoError(t, err)
	assert.Empty(t, environ, "their credential helper and their ssh agent")
}
