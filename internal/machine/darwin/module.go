package darwin

import "go.uber.org/fx"

// Module provides the Machine of this Mac.
var Module = fx.Module("darwin", fx.Provide(New))
