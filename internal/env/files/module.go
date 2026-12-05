package files

import (
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
)

// Module provides the registry of the environments of the root, in the folder of the service.
var Module = fx.Module("files", fx.Provide(func(paths machine.Paths) env.Registry {
	return NewRegistry(paths.Registry())
}))
