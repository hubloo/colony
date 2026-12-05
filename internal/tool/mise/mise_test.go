package mise_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/tool"
	"github.com/hubloo/colony/internal/tool/mise"
	"github.com/hubloo/colony/internal/tool/tooltest"
)

// fakeMise installs <tool>@<version> as the mise of the root would, a folder under
// MISE_DATA_DIR (java with its build), and writes each call beside its data. It knows no
// toolchain named unknown-toolchain, and installs nothing of one named hollow.
const fakeMise = `#!/bin/sh
echo "$* MISE_DATA_DIR=$MISE_DATA_DIR MISE_CACHE_DIR=$MISE_CACHE_DIR MISE_STATE_DIR=$MISE_STATE_DIR MISE_CEILING_PATHS=$MISE_CEILING_PATHS MISE_ENV=$MISE_ENV RUSTUP_HOME=$RUSTUP_HOME RUSTUP_TOOLCHAIN=$RUSTUP_TOOLCHAIN CARGO_HOME=$CARGO_HOME HOME=$HOME PWD=$(pwd -P)" >> "$MISE_DATA_DIR/../calls"
[ "$1" = install ] || exit 2
shift
[ "$1" = --force ] && shift
tool="${1%@*}"; version="${1#*@}"
[ "$tool" = unknown-toolchain ] && { echo "mise ERROR $tool not found in mise tool registry"; exit 1; }
[ "$tool" = hollow ] && exit 0
[ "$tool" = java ] && version="$version+13.0.LTS"
rm -rf "$MISE_STATE_DIR/incomplete-installs/$tool/$version" "$MISE_CACHE_DIR/$tool/$version"
mkdir -p "$MISE_DATA_DIR/installs/$tool/$version/bin"
`

// root makes the tools of a root holding the fake mise, and gives its layout.
func root(t *testing.T) mise.Layout {
	t.Helper()
	dir := t.TempDir()
	layout := mise.Layout{Root: dir, Tools: filepath.Join(dir, "tools"), Cache: filepath.Join(dir, "cache")}
	require.NoError(t, os.MkdirAll(filepath.Join(layout.Tools, "bin"), 0o750))
	require.NoError(t, os.MkdirAll(layout.Data(), 0o750))
	require.NoError(t, os.WriteFile(layout.Program(), []byte(fakeMise), 0o700)) //nolint:gosec // the program of the test
	return layout
}

func calls(t *testing.T, layout mise.Layout) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(layout.Tools, "calls"))
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	return string(data)
}

func TestTheContract(t *testing.T) {
	t.Parallel()
	tooltest.RunToolchains(t, func(t *testing.T) tool.Toolchains {
		return mise.NewToolchains(root(t), []string{"PATH=/usr/bin:/bin"})
	})
}

func TestMiseKeepsEverythingUnderTheRoot(t *testing.T) {
	t.Parallel()
	layout := root(t)
	toolchains := mise.NewToolchains(layout, []string{
		"PATH=/usr/bin:/bin", "HOME=/Users/you", "MISE_ENV=staging", "MISE_DATA_DIR=/Users/you/.local/share/mise",
		"RUSTUP_TOOLCHAIN=nightly", "CARGO_HOME=/Users/you/.cargo",
	})

	require.NoError(t, toolchains.Install(t.Context(), "node", "24.11.0"))

	line := calls(t, layout)
	assert.Contains(t, line, "install node@24.11.0 ")
	data, err := filepath.EvalSymlinks(layout.Data())
	require.NoError(t, err)
	root, err := filepath.EvalSymlinks(layout.Root)
	require.NoError(t, err)
	assert.Contains(t, line, "PWD="+data, "in its own folder of the root, never the caller's")
	assert.True(t, strings.HasPrefix(data, root+string(filepath.Separator)))
	assert.Contains(t, line, "MISE_CEILING_PATHS="+layout.Root+" ", "no setting looked for above the root")
	assert.Contains(t, line, "MISE_ENV= ", "none of the user's settings of mise")
	assert.Contains(t, line, "RUSTUP_TOOLCHAIN= ", "nor of rust")
	for _, want := range []string{
		"MISE_DATA_DIR=" + layout.Data(),
		"MISE_CACHE_DIR=" + filepath.Join(layout.Cache, "mise"),
		"MISE_STATE_DIR=" + filepath.Join(layout.Data(), "state"),
		"RUSTUP_HOME=" + layout.Rustup(),
		"CARGO_HOME=" + layout.Cargo(),
		"HOME=/Users/you",
	} {
		assert.Contains(t, line, want)
	}
	assert.Equal(t, filepath.Join(layout.Tools, "rustup"), layout.Rustup())
	assert.Equal(t, filepath.Join(layout.Tools, "cargo"), layout.Cargo())
	assert.Contains(t, layout.Environ(), "MISE_YES=1")
}

func TestAVersionWithItsBuild(t *testing.T) {
	t.Parallel()
	layout := root(t)
	toolchains := mise.NewToolchains(layout, nil)
	installs := layout.Installs("java")
	build := filepath.Join(installs, "21.0.2+13.0.LTS")
	require.NoError(t, os.MkdirAll(filepath.Join(build, "bin"), 0o750))
	require.NoError(t, os.Symlink("./21.0.2+13.0.LTS", filepath.Join(installs, "21")))

	dir, ok := toolchains.Find("java", "21.0.2")

	assert.True(t, ok)
	assert.Equal(t, build, dir, "mise names java with its build")
	_, ok = toolchains.Find("java", "21.0.1")
	assert.False(t, ok, "another version is not this one")
	assert.Equal(t, map[string][]string{"java": {"21.0.2"}}, toolchains.Installed(), "the alias 21 left out")

	require.NoError(t, toolchains.Install(t.Context(), "java", "17.0.2"))
	dir, ok = toolchains.Find("java", "17.0.2")
	assert.True(t, ok)
	assert.Equal(t, filepath.Join(installs, "17.0.2+13.0.LTS"), dir)
}

func TestAVersionLinkedOutOfItsFolder(t *testing.T) {
	t.Parallel()
	layout := root(t)
	toolchains := mise.NewToolchains(layout, nil)
	require.NoError(t, os.MkdirAll(filepath.Join(layout.Cargo(), "bin"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(layout.Cargo(), "bin", "rustc"), nil, 0o600))
	require.NoError(t, os.MkdirAll(layout.Installs("rust"), 0o750))
	require.NoError(t, os.Symlink(filepath.Join(layout.Cargo(), "bin"), filepath.Join(layout.Installs("rust"), "1.99.1")))
	require.NoError(t, os.Symlink(filepath.Join(layout.Tools, "nowhere"), filepath.Join(layout.Installs("rust"), "1.98.0")))

	dir, ok := toolchains.Find("rust", "1.99.1")

	assert.True(t, ok, "rust links to the proxies of the cargo of the root")
	assert.Equal(t, filepath.Join(layout.Installs("rust"), "1.99.1"), dir)
	_, ok = toolchains.Find("rust", "1.98.0")
	assert.False(t, ok, "a broken link is not installed")
	assert.Equal(t, map[string][]string{"rust": {"1.99.1"}}, toolchains.Installed())
}

func TestAnInstallThatNeverFinishedIsNotInstalled(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(t *testing.T, layout mise.Layout){
		"marked unfinished by mise": func(t *testing.T, layout mise.Layout) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(layout.Installs("node"), "24.11.0", "bin"), 0o750))
			marker := filepath.Join(layout.Data(), "state", "incomplete-installs", "node", "24.11.0")
			require.NoError(t, os.MkdirAll(marker, 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(marker, "incomplete"), nil, 0o600))
		},
		"marked unfinished by an older mise": func(t *testing.T, layout mise.Layout) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(layout.Installs("node"), "24.11.0", "bin"), 0o750))
			marker := filepath.Join(layout.Cache, "mise", "node", "24.11.0")
			require.NoError(t, os.MkdirAll(marker, 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(marker, "incomplete"), nil, 0o600))
		},
		"an empty folder": func(t *testing.T, layout mise.Layout) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(layout.Installs("node"), "24.11.0"), 0o750))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			layout := root(t)
			leave(t, layout)
			toolchains := mise.NewToolchains(layout, nil)

			_, ok := toolchains.Find("node", "24.11.0")
			assert.False(t, ok)
			assert.Empty(t, toolchains.Installed())
			require.NoError(t, toolchains.Install(t.Context(), "node", "24.11.0"))
			assert.Contains(t, calls(t, layout), "install --force node@24.11.0", "made again whole")
			_, ok = toolchains.Find("node", "24.11.0")
			assert.True(t, ok)
		})
	}
}

func TestAnInstallThatLeavesNothingFails(t *testing.T) {
	t.Parallel()
	toolchains := mise.NewToolchains(root(t), nil)

	err := toolchains.Install(t.Context(), "hollow", "1.0.0")

	require.ErrorIs(t, err, tool.ErrToolchain)
	require.ErrorContains(t, err, "mise installed nothing whole")
}

func TestAFailedInstallSaysWhy(t *testing.T) {
	t.Parallel()
	toolchains := mise.NewToolchains(root(t), nil)

	err := toolchains.Install(t.Context(), tooltest.UnknownToolchain, "1.0.0")

	require.ErrorContains(t, err, "not found in mise tool registry")
}

func TestWithoutMise(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	toolchains := mise.NewToolchains(mise.Layout{Root: dir, Tools: dir, Cache: dir}, nil)

	err := toolchains.Install(t.Context(), "node", "24.11.0")

	require.ErrorIs(t, err, tool.ErrToolchain)
	require.ErrorContains(t, err, "colony doctor --fix installs it")
	assert.Empty(t, toolchains.Installed())
}

func TestInstalledSkipsWhatIsNoVersion(t *testing.T) {
	t.Parallel()
	layout := root(t)
	for _, path := range []string{"node/24.11.0/bin", "node/lts/bin", ".cache/x", "pnpm/10.33.0/x"} {
		require.NoError(t, os.MkdirAll(filepath.Join(layout.Data(), "installs", path), 0o750))
	}
	require.NoError(t, os.WriteFile(filepath.Join(layout.Data(), "installs", "node", ".lock"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(layout.Data(), "installs", "file"), nil, 0o600))
	require.NoError(t, os.Chmod(filepath.Join(layout.Data(), "installs", "pnpm"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(layout.Data(), "installs", "pnpm"), 0o750) }) //nolint:gosec // a folder of the test

	assert.Equal(t, map[string][]string{"node": {"24.11.0"}}, mise.NewToolchains(layout, nil).Installed())
}

func TestForTheRoot(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	toolchains := mise.ForRoot(paths)

	err := toolchains.Install(t.Context(), "node", "24.11.0")

	require.ErrorContains(t, err, filepath.Join(paths.Tools(), "bin", "mise"), "the mise of the tools of the root")
	assert.Empty(t, toolchains.Installed())
}

func TestTheCommandsRunTheVersionsOfTheRoot(t *testing.T) {
	t.Parallel()
	layout := root(t)
	toolchains := mise.NewToolchains(layout, []string{"PATH=/usr/bin:/bin"})
	for _, v := range []string{"bun@1.4.5", "java@21.0.2"} {
		name, version, _ := strings.Cut(v, "@")
		require.NoError(t, toolchains.Install(t.Context(), name, version))
	}
	pnpm := filepath.Join(layout.Installs("pnpm"), "10.33.0")
	require.NoError(t, os.MkdirAll(pnpm, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pnpm, "pnpm"), nil, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(layout.Cargo(), "bin"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(layout.Cargo(), "bin", "rustc"), nil, 0o600))
	require.NoError(t, os.MkdirAll(layout.Installs("rust"), 0o750))
	require.NoError(t, os.Symlink(filepath.Join(layout.Cargo(), "bin"), filepath.Join(layout.Installs("rust"), "1.91.0")))
	run := mise.RootOf(machine.Paths{Root: layout.Root})
	environ := []string{"HOME=/Users/you", "PATH=/Users/you/.bun/bin:/usr/bin:/bin", "RUSTUP_TOOLCHAIN=nightly", "JAVA_HOME=/elsewhere"}

	got, ok := run("bun", "1.4.5", environ)
	require.True(t, ok)
	assert.Equal(t, []string{
		"HOME=/Users/you", "RUSTUP_TOOLCHAIN=nightly", "JAVA_HOME=/elsewhere",
		"PATH=" + filepath.Join(layout.Installs("bun"), "1.4.5", "bin") + ":/Users/you/.bun/bin:/usr/bin:/bin",
	}, got,
		"its bin first on the PATH, the rest as it was")
	assert.Equal(t, "PATH=/Users/you/.bun/bin:/usr/bin:/bin", environ[1], "the environment given is left as it is")

	got, ok = run("pnpm", "10.33.0", environ)
	require.True(t, ok)
	assert.Contains(t, got, "PATH="+pnpm+":/Users/you/.bun/bin:/usr/bin:/bin", "a toolchain with its program at its root")

	got, ok = run("java", "21.0.2", environ)
	require.True(t, ok)
	java := filepath.Join(layout.Installs("java"), "21.0.2+13.0.LTS")
	assert.Contains(t, got, "JAVA_HOME="+java)
	assert.NotContains(t, got, "JAVA_HOME=/elsewhere")
	assert.Contains(t, got, "PATH="+filepath.Join(java, "bin")+":/Users/you/.bun/bin:/usr/bin:/bin")

	got, ok = run("rust", "1.91.0", environ)
	require.True(t, ok)
	assert.Contains(t, got, "RUSTUP_HOME="+layout.Rustup())
	assert.Contains(t, got, "RUSTUP_TOOLCHAIN=1.91.0")
	assert.NotContains(t, got, "RUSTUP_TOOLCHAIN=nightly")
	assert.Contains(t, got, "PATH="+filepath.Join(layout.Installs("rust"), "1.91.0")+":/Users/you/.bun/bin:/usr/bin:/bin",
		"the proxies of rustup in the cargo of the root")
	for _, kv := range got {
		assert.False(t, strings.HasPrefix(kv, "CARGO_HOME="), "cargo writes its downloads in the home of the command")
	}

	got, ok = run("bun", "1.4.5", []string{"HOME=/Users/you"})
	require.True(t, ok)
	assert.Contains(t, got, "PATH="+filepath.Join(layout.Installs("bun"), "1.4.5", "bin"), "an environment without a PATH")

	_, ok = run("bun", "1.3.11", environ)
	assert.False(t, ok, "a version the root does not hold")
	_, ok = run("node", "24.11.0", environ)
	assert.False(t, ok, "a toolchain the root has none of")
}
