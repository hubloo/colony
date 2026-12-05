package doctor

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/hubloo/colony/internal/machine"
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
}

func TestTheToolchainsOfTheUserAreFoundForTheRootOfColony(t *testing.T) {
	t.Parallel()
	toolchains := mocks.NewToolchains(t)
	toolchains.EXPECT().Find(mock.Anything, "/", map[string]string{"bun": "1.4.5"}, mock.Anything).Return(toolchain.Found{}, nil).Once()
	var asked []machine.Paths
	has := UserToolchains(func() (machine.Paths, error) { return machine.Paths{Root: "/Volumes/colony"}, nil },
		func(paths machine.Paths) toolchain.Toolchains { asked = append(asked, paths); return toolchains })

	assert.True(t, has(t.Context(), "bun", "1.4.5"))
	assert.Equal(t, []machine.Paths{{Root: "/Volumes/colony"}}, asked, "the root the runs find them in")

	broken := UserToolchains(func() (machine.Paths, error) { return machine.Paths{}, errors.New("no root") },
		func(machine.Paths) toolchain.Toolchains {
			t.Fatal("a root that cannot be read has no toolchains")
			return nil
		})
	assert.False(t, broken(t.Context(), "bun", "1.4.5"))
}
