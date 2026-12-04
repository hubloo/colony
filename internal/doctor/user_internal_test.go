package doctor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/internal/toolchain/mocks"
)

func TestTheToolchainsOfTheUser(t *testing.T) {
	t.Parallel()
	toolchains := mocks.NewToolchains(t)
	environ := []string{"PATH=/Users/you/.local/bin:/usr/bin:/bin"}
	toolchains.EXPECT().Find(mock.Anything, "/", map[string]string{"go": "1.27.1"}, environ).Return(toolchain.Found{}, nil).Once()
	toolchains.EXPECT().Find(mock.Anything, "/", map[string]string{"node": "24.11.0"}, environ).Return(toolchain.Found{}, toolchain.ErrMissingToolchain).Once()

	has := userHas(toolchains, environ)

	assert.True(t, has(t.Context(), "go", "1.27.1"))
	assert.False(t, has(t.Context(), "node", "24.11.0"), "another version, or none")
	assert.NotNil(t, UserToolchains(toolchains))
}
