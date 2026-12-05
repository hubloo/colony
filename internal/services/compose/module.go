package compose

import (
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Module provides the containers of the service: docker compose on the engine of containers of
// the Mac, whose socket is in the home of the user (OrbStack, Docker Desktop), or the one of the
// system without one.
var Module = fx.Module("compose", fx.Provide(func() services.Containers {
	home, _ := config.Home()
	return New(home, config.Environ())
}))
