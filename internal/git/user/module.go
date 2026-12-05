package user

import "go.uber.org/fx"

// Module provides the identity and the credentials of the user to the service.
var Module = fx.Module("user", fx.Provide(NewIdentity, NewCredentials))
