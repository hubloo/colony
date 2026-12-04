// Package config holds the configuration of the service and of the command line, read from the
// environment (docs/conventions/config.md).
package config

import (
	"github.com/hubloo/colony/pkg/client"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Config is the configuration of Colony. Every field has a default: Colony needs no environment.
type Config struct {
	// Root holds everything Colony keeps: the state of the service and its socket, the clones,
	// the environments and the caches. Load fills it with client.DefaultRoot when the environment
	// leaves it empty.
	Root string `env:"COLONY_ROOT"`
	// LogLevel is one of debug, info, warn and error.
	LogLevel string `env:"COLONY_LOG_LEVEL" envDefault:"info"`
	// LogPretty writes human-readable logs instead of JSON lines.
	LogPretty bool `env:"COLONY_LOG_PRETTY"`
}

// Load reads the configuration from the environment and refuses a root the service cannot live
// in (client.CheckRoot).
func Load() (Config, error) {
	cfg, err := config.Load[Config]()
	if err != nil {
		return Config{}, err //nolint:wrapcheck // already says what failed
	}
	if cfg.Root == "" {
		if cfg.Root, err = client.DefaultRoot(); err != nil {
			return Config{}, err //nolint:wrapcheck // already says what failed
		}
	}
	if err := client.CheckRoot(cfg.Root); err != nil {
		return Config{}, err //nolint:wrapcheck // already says what failed
	}
	return cfg, nil
}

// Paths are the files of the service under the root.
func (c Config) Paths() client.Paths {
	return client.Paths{Root: c.Root}
}
