// Package doctor sets the Mac up for the work its machine.yaml wants (colony doctor --fix): the
// tools of the catalog, the toolchains the user lacks and the Android SDK, all under the root.
package doctor

import (
	"context"
	"errors"
)

// ErrNoJava is returned when the Android SDK is wanted without a java to run sdkmanager on.
var ErrNoJava = errors.New("NO_JAVA")

// AndroidSDK is the Android SDK of the root, which the builds, adb and the emulators use.
type AndroidSDK interface {
	// Install installs packages of the SDK as sdkmanager names them (platform-tools,
	// platforms;android-36, system-images;android-36;google_apis;arm64-v8a), their licenses
	// accepted, on the java of javaHome, or on the java of the PATH when javaHome is empty.
	Install(ctx context.Context, javaHome string, packages []string) error
	// Installed lists the packages of the SDK installed, its system images among them, sorted.
	Installed() ([]string, error)
}
