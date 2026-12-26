package fetcher

import (
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/config"
)

// Module provides the clients that fetch when the root is shared, and nil when it is not.
var Module = fx.Module("fetcher", fx.Provide(func(cfg config.Config) *Fetchers {
	if cfg.Group == "" {
		return nil
	}
	return New()
}))
