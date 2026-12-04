package doctor

import (
	"context"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/pkg/kit/config"
)

// UserToolchains says which versions of the toolchains the user already has, as the toolchains of
// their commands find them with the environment of Colony, the one of the user who runs it. Each
// is asked in the root folder of the disk, never in the current folder: the versions of the user,
// not those the settings of a project there would choose.
func UserToolchains(toolchains toolchain.Toolchains) machine.UserHas {
	return userHas(toolchains, config.Environ())
}

// neutral is the folder the toolchains of the user are asked in: no project's.
const neutral = "/"

func userHas(toolchains toolchain.Toolchains, environ []string) machine.UserHas {
	return func(ctx context.Context, name, version string) bool {
		_, err := toolchains.Find(ctx, neutral, map[string]string{name: version}, environ)
		return err == nil
	}
}
