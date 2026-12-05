package gitcli

import "go.uber.org/fx"

// Module provides the Git of the service: git by its command line.
var Module = fx.Module("gitcli", fx.Provide(New))
