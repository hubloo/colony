// Package config holds the configuration of the service and of the command line, read from the
// environment (docs/conventions/config.md).
package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/hubloo/colony/pkg/client"
	"github.com/hubloo/colony/pkg/kit/config"
)

// ErrInvalidMocksAddr is returned for an address of the mocks that is not on the loopback.
var ErrInvalidMocksAddr = errors.New("INVALID_MOCKS_ADDR")

// Config is the configuration of Colony. Every field has a default: Colony needs no environment.
type Config struct {
	// Root holds everything Colony keeps: the state of the service and its socket, the clones,
	// the environments and the caches. Load fills it with client.DefaultRoot when the environment
	// leaves it empty.
	Root string `env:"COLONY_ROOT"`
	// Group is the group of the Mac whose accounts share the root (docs/shared-root.md): they reach
	// the service, and each fetches with its own credentials. Empty, the root is the one of the
	// account that runs the service. Only the service reads it: its clients ask it.
	Group string `env:"COLONY_GROUP"`
	// LogLevel is one of debug, info, warn and error.
	LogLevel string `env:"COLONY_LOG_LEVEL" envDefault:"info"`
	// LogPretty writes human-readable logs instead of JSON lines.
	LogPretty bool `env:"COLONY_LOG_PRETTY"`
	// MocksAddr is where the service answers the mocks of the environments: an IP of the loopback
	// and a port (docs/mocks.md), 0 for any port free.
	MocksAddr string `env:"COLONY_MOCKS_ADDR" envDefault:"127.0.0.1:19990"`
}

// Load reads the configuration from the environment and refuses a root the service cannot live
// in (client.CheckRoot), and an address of the mocks off the loopback.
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
	if err := CheckMocksAddr(cfg.MocksAddr); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// CheckMocksAddr refuses an address of the mocks that is not an IP of the loopback and a port:
// the mocks are on the Mac alone, never reached from the network.
func CheckMocksAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%w: %q is no host:port (COLONY_MOCKS_ADDR)", ErrInvalidMocksAddr, addr)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%w: %q is not on the loopback (COLONY_MOCKS_ADDR): the mocks are on the Mac alone, 127.0.0.1:<port>", ErrInvalidMocksAddr, addr)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || strconv.FormatUint(n, 10) != port {
		return fmt.Errorf("%w: %q has no port from 0 to 65535 (COLONY_MOCKS_ADDR)", ErrInvalidMocksAddr, addr)
	}
	return nil
}

// Paths are the files of the service under the root.
func (c Config) Paths() client.Paths {
	return client.Paths{Root: c.Root}
}
