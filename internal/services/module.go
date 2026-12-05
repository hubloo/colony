package services

import (
	"context"
	"slices"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
)

// Module provides the Services of the workspaces of the root, on the containers of its technology,
// the colony.yaml of the default branch of each repository saying what they are: an environment
// that goes gives back its part of them, and the queue takes their memory out of the budget of
// the Mac.
var Module = fx.Module("services",
	fx.Provide(newServices, servicesMemory),
	fx.Invoke(func(envs *env.Manager, s Services) { envs.Services = s }),
)

func newServices(paths machine.Paths, envs *env.Manager, containers Containers) Services {
	return New(Options{Paths: paths, Containers: containers, Workspaces: MainFiles{Envs: envs}, Records: envs})
}

// servicesMemory is the memory the services of every workspace of the root declare, which the
// engine of containers takes out of what the runs of the Mac may take.
func servicesMemory(envs *env.Manager) machine.ServicesMemory {
	files := MainFiles{Envs: envs}
	return func(ctx context.Context) (colonyfile.Memory, error) {
		workspaces, err := files.Workspaces()
		if err != nil {
			return 0, err
		}
		slices.Sort(workspaces)
		return Memory(ctx, files, workspaces)
	}
}
