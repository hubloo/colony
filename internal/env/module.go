package env

import (
	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/machine"
)

// Module provides the Manager of the repositories and environments of the root. Its registry, its
// git, its cloner, its identity and its credentials come from the modules of their technologies;
// the run engine and the cleanup plug in its Runs and its Room. The clients of a shared root fetch
// its repositories.
var Module = fx.Module("env", fx.Provide(newManager))

func newManager(paths machine.Paths, registry Registry, g git.Git, c cloner.Cloner, identity git.Identity, credentials git.Credentials, fetchers *fetcher.Fetchers, log zerolog.Logger) *Manager {
	m := NewManager(paths, registry, g, c, identity, credentials)
	m.Log = log.With().Str("module", "env").Logger()
	if fetchers != nil {
		m.Fetch = fetchers.Fetch
	}
	return m
}
