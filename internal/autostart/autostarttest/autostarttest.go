// Package autostarttest is the contract every Autostart passes.
package autostarttest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/autostart"
)

// Service is a service whose paths are absolute and made up.
var Service = autostart.Service{
	Program: "/Users/you/go/bin/colony",
	Root:    "/Users/you/.colony",
	Log:     "/Users/you/.colony/colony/colony.log",
}

// Run runs the contract against the subjects open returns, each one new.
func Run(t *testing.T, open func(t *testing.T) autostart.Autostart) {
	t.Helper()

	t.Run("starts nothing before it is installed", func(t *testing.T) {
		installed, err := open(t).Installed(t.Context())

		require.NoError(t, err)
		assert.False(t, installed)
	})

	t.Run("installs the service", func(t *testing.T) {
		a := open(t)

		require.NoError(t, a.Install(t.Context(), Service))

		installed, err := a.Installed(t.Context())
		require.NoError(t, err)
		assert.True(t, installed)
	})

	t.Run("installs the service again over itself", func(t *testing.T) {
		a := open(t)
		require.NoError(t, a.Install(t.Context(), Service))

		moved := Service
		moved.Root = "/Volumes/Colony"
		require.NoError(t, a.Install(t.Context(), moved))

		installed, err := a.Installed(t.Context())
		require.NoError(t, err)
		assert.True(t, installed)
	})

	t.Run("uninstalls the service", func(t *testing.T) {
		a := open(t)
		require.NoError(t, a.Install(t.Context(), Service))

		require.NoError(t, a.Uninstall(t.Context()))

		installed, err := a.Installed(t.Context())
		require.NoError(t, err)
		assert.False(t, installed)
	})

	t.Run("uninstalls nothing without failing", func(t *testing.T) {
		require.NoError(t, open(t).Uninstall(t.Context()))
	})

	t.Run("refuses a service whose paths are not absolute", func(t *testing.T) {
		a := open(t)
		for _, service := range []autostart.Service{
			{Program: "colony", Root: Service.Root, Log: Service.Log},
			{Program: Service.Program, Root: ".colony", Log: Service.Log},
			{Program: Service.Program, Root: Service.Root, Log: "colony.log"},
		} {
			require.ErrorIs(t, a.Install(t.Context(), service), autostart.ErrInvalid, service)
		}
		installed, err := a.Installed(t.Context())
		require.NoError(t, err)
		assert.False(t, installed, "nothing refused is installed")
	})

	t.Run("names what it writes", func(t *testing.T) {
		assert.NotEmpty(t, open(t).Where())
	})
}
