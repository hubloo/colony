// Package sdkmanager installs the Android SDK of the root with the sdkmanager of the catalog of
// tools: its licenses accepted, then the packages asked for, into the folder of the SDK.
package sdkmanager

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/doctor"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/kit/config"
)

type sdkmanager struct {
	sdk     string
	program string
	environ []string
}

// NewAndroidSDK installs the Android SDK into the folder sdk with the sdkmanager program (its
// link in the tools of the root), run with environ.
func NewAndroidSDK(sdk, program string, environ []string) doctor.AndroidSDK {
	return &sdkmanager{sdk: sdk, program: program, environ: environ}
}

// licenseAnswers accepts each license sdkmanager asks about: the SDK is for development alone.
var licenseAnswers = strings.Repeat("y\n", 64)

// Install accepts the licenses of the SDK, then installs the packages, in one call of sdkmanager
// each, from where its link leads: it finds its own files beside it.
func (s *sdkmanager) Install(ctx context.Context, javaHome string, packages []string) error {
	program, err := filepath.EvalSymlinks(s.program)
	if err != nil {
		return fmt.Errorf("sdkmanager: %w: colony doctor --fix installs android-cmdline-tools", err)
	}
	environ := slices.Clone(s.environ)
	if javaHome != "" {
		environ = append(environ, "JAVA_HOME="+javaHome)
	}
	// It runs in the folder of the SDK, never in the one of whoever runs Colony.
	if err := os.MkdirAll(s.sdk, 0o755); err != nil { //nolint:gosec // an SDK every command reads
		return fmt.Errorf("android sdk: %w", err)
	}
	root := "--sdk_root=" + s.sdk
	for _, args := range [][]string{{root, "--licenses"}, append([]string{root, "--install"}, packages...)} {
		cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // the sdkmanager of the root, no shell
		cmd.Dir = s.sdk
		cmd.Env = environ
		cmd.Stdin = strings.NewReader(licenseAnswers)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("sdkmanager %s: %w: %s", args[1], err, lastLines(string(out), 5))
		}
	}
	return nil
}

// Installed reads the packages of the SDK as sdkmanager names them: each folder holding a
// package.xml, one level down (platform-tools) or two (platforms;android-36), and each system image
// once it holds its system.img (system-images;android-36;google_apis;arm64-v8a).
func (s *sdkmanager) Installed() ([]string, error) {
	var packages []string
	for _, pattern := range []string{"*/package.xml", "*/*/package.xml", "system-images/*/*/*/system.img"} {
		matches, err := filepath.Glob(filepath.Join(s.sdk, pattern))
		if err != nil {
			return nil, fmt.Errorf("android sdk: %w", err)
		}
		for _, m := range matches {
			parts := strings.Split(strings.TrimPrefix(filepath.Dir(m), s.sdk+string(filepath.Separator)), string(filepath.Separator))
			if parts[0] == "system-images" && len(parts) != 4 {
				continue
			}
			packages = append(packages, strings.Join(parts, ";"))
		}
	}
	slices.Sort(packages)
	return packages, nil
}

// lastLines is the end of the output of a program, where it says why it failed.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ForRoot installs the Android SDK of the root of paths with the sdkmanager the catalog of tools
// links, run with the environment of Colony (its PATH, its HOME).
func ForRoot(paths machine.Paths) doctor.AndroidSDK {
	return NewAndroidSDK(paths.AndroidSDK(), filepath.Join(paths.Tools(), "bin", "android-cmdline-tools"), config.Environ())
}
