// Package doctortest is the contract every AndroidSDK passes.
package doctortest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/doctor"
)

// UnknownPackage is a package of the Android SDK no implementation installs: the sdkmanager an
// implementation is tested with fails on it, as the real one fails on a package it does not know.
const UnknownPackage = "unknown;package"

// Image is a system image of the Android SDK, as sdkmanager names it.
const Image = "system-images;android-36;google_apis;arm64-v8a"

// RunAndroidSDK runs the contract against the AndroidSDK open returns, each new and empty.
func RunAndroidSDK(t *testing.T, open func(t *testing.T) doctor.AndroidSDK) {
	t.Helper()

	t.Run("has nothing before it installs", func(t *testing.T) {
		installed, err := open(t).Installed()

		require.NoError(t, err)
		assert.Empty(t, installed)
	})

	t.Run("installs packages and images", func(t *testing.T) {
		sdk := open(t)

		require.NoError(t, sdk.Install(t.Context(), "", []string{"platform-tools", "platforms;android-36", Image}))
		require.NoError(t, sdk.Install(t.Context(), "", []string{"emulator"}))

		installed, err := sdk.Installed()
		require.NoError(t, err)
		assert.Equal(t, []string{"emulator", "platform-tools", "platforms;android-36", Image}, installed)
	})

	t.Run("fails on a package it cannot install", func(t *testing.T) {
		require.Error(t, open(t).Install(t.Context(), "", []string{UnknownPackage}))
	})
}
