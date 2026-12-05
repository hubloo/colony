package app_test

import (
	"context"
	"time"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/userenv"
)

// mac is a Mac measured at once, the same on every Mac the tests run on.
type mac struct{}

func (mac) Observe(context.Context) (machine.Observed, error) {
	return machine.Observed{At: time.Now(), CPU: 8, Memory: 16 << 30, Disk: machine.Disk{Total: 1 << 40, Free: 1 << 39, Filesystem: "apfs"}}, nil
}

func (mac) XcodeApps(context.Context) map[string]string { return nil }

func (mac) Disk(string) (machine.Disk, error) {
	return machine.Disk{Total: 1 << 40, Free: 1 << 39, Filesystem: "apfs"}, nil
}

// userEnv is the environment of a user, the same at every call.
type userEnv []string

func (u userEnv) Environ(context.Context) []string { return u }

// quick replaces what makes a service slow to start, or depend on the Mac of the developer: the
// measure of the Mac, and the login shell of its user.
func quick() fx.Option {
	return fx.Options(
		fx.Decorate(func() machine.Machine { return mac{} }),
		fx.Decorate(func() userenv.Environment { return userEnv{"PATH=/usr/bin:/bin", "LC_ALL=C"} }),
	)
}
