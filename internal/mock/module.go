package mock

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
)

// Module provides the Listener of the mocks of the environments of the root, which answers them
// at the address of the configuration (DefaultAddr) from the start of the service to its stop, the
// keys of their URLs made with the secret of the root (SecretFile).
var Module = fx.Module("mock", fx.Provide(newListener), fx.Invoke(func(*Listener) {}))

func newListener(lc fx.Lifecycle, cfg config.Config, paths machine.Paths, registry env.Registry, log zerolog.Logger) (*Listener, error) {
	secret, err := LoadSecret(paths.Colony())
	if err != nil {
		return nil, err
	}
	addr := cfg.MocksAddr
	if addr == "" {
		addr = DefaultAddr
	}
	l, err := NewListener(addr, secret, Registered(registry), log.With().Str("module", "mock").Logger())
	if err != nil {
		return nil, err
	}
	lc.Append(fx.Hook{OnStart: l.Start, OnStop: l.Stop})
	return l, nil
}

// Registered lists the environments of a registry as the mocks know them, each with its own
// worktree. base/, which has no record, is never among them: it reaches no mock.
func Registered(registry env.Registry) func(ctx context.Context) ([]Environment, error) {
	return func(context.Context) ([]Environment, error) {
		records, err := registry.List()
		if err != nil {
			return nil, fmt.Errorf("the registry: %w", err)
		}
		envs := make([]Environment, 0, len(records))
		for _, rec := range records {
			for _, c := range rec.Checkouts {
				if !c.ReadOnly {
					envs = append(envs, Environment{Name: rec.Name, Created: rec.Created, Worktree: c.Path})
					break
				}
			}
		}
		return envs, nil
	}
}
