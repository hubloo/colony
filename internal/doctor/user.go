package doctor

import (
	"context"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/pkg/kit/config"
)

// UserToolchains says which versions of the toolchains the commands of the user find, through the
// Toolchains toolchainsOf gives for the root loadPaths reads, the one the runs find them through:
// the user's own, as their environment (the one of Colony) runs them, else the root's. Each is
// asked in the root folder of the disk, never in the current folder: the versions of the user,
// not those the settings of a project there would choose.
func UserToolchains(loadPaths func() (machine.Paths, error), toolchainsOf func(machine.Paths) toolchain.Toolchains) machine.UserHas {
	return func(ctx context.Context, name, version string) bool {
		paths, err := loadPaths()
		if err != nil {
			return false
		}
		return userHas(toolchainsOf(paths), config.Environ())(ctx, name, version)
	}
}

// neutral is the folder the toolchains of the user are asked in: no project's.
const neutral = "/"

func userHas(toolchains toolchain.Toolchains, environ []string) machine.UserHas {
	return func(ctx context.Context, name, version string) bool {
		_, err := toolchains.Find(ctx, neutral, map[string]string{name: version}, environ)
		return err == nil
	}
}
