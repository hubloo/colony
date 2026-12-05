package database

import (
	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/services"
)

// Module provides the Databases of the environments, on the services of their workspaces, their
// migrations and seeds that are commands run by the Runner the run engine gives, what they change
// kept on the records of the environments.
var Module = fx.Module("database", fx.Provide(func(data services.Services, runner Runner, envs *env.Manager, log zerolog.Logger) Database {
	return New(Options{Data: data, Runner: runner, Records: envs, Log: log})
}))
