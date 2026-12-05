package base

import (
	"context"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/prebuild"
	"github.com/hubloo/colony/internal/run"
)

// Module provides the keeper of base/, and keeps every repository on its default branch for the
// life of the service.
var Module = fx.Module("base", fx.Provide(newKeeper))

// keeperParams are what the keeper is made of; the builds of base/ when the service runs them, and
// the templates of the databases when it runs the services.
type keeperParams struct {
	fx.In
	Lifecycle fx.Lifecycle
	Envs      *env.Manager
	Runner    *run.Runner
	Prebuilds *prebuild.Prebuilds `optional:"true"`
	Databases database.Database   `optional:"true"`
	Log       zerolog.Logger
}

func newKeeper(p keeperParams) *Keeper {
	log := p.Log.With().Str("module", "base").Logger()
	k := New(p.Envs, p.Runner, log)
	k.Databases = p.Databases
	if p.Prebuilds != nil {
		k.Prebuild = func(repo env.Repo) {
			if err := p.Prebuilds.Start(repo); err != nil {
				log.Warn().Err(err).Str("repo", repo.String()).Msg("the targets of base/ not built")
			}
		}
	}
	lc := p.Lifecycle
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			k.passes.Add(1)
			go func() {
				defer k.passes.Done()
				k.Keep(k.life, Every)
			}()
			return nil
		},
		OnStop: k.Close,
	})
	return k
}
