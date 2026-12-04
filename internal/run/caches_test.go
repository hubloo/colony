package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/run"
)

func TestTheCachesOfTheToolsAreUnderTheRoot(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: `echo "$GOCACHE $GOMODCACHE $npm_config_store_dir $CCACHE_DIR $XDG_CACHE_HOME"`, CPU: 1, Memory: gb},
	})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	cache := filepath.Join(f.paths.Root, "cache")
	assert.Equal(t, strings.Join([]string{
		filepath.Join(cache, "go-build"), filepath.Join(cache, "go-mod"), filepath.Join(cache, "pnpm-store"),
		filepath.Join(cache, "ccache"), filepath.Join(cache, "xdg"),
	}, " ")+"\n", out, "one cache per tool, shared by every environment, never the home of the user")
	assert.Len(t, run.CacheEnv(cache), 21)
}

func TestATrustedRunHasCachesOfItsOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: `echo "$COLONY_CACHE $GOCACHE"`, CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	repo := filepath.Join(f.paths.Root, "repos", "acme", "api")
	assert.Equal(t, filepath.Join(repo, "cache")+" "+filepath.Join(f.paths.Root, "cache", "go-build")+"\n", out)

	f.env.Trusted = true
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(repo, "cache-trusted")+" "+filepath.Join(f.paths.Root, "cache-trusted", "go-build")+"\n", out)
	f.file.Commands["test"] = colonyfile.Command{Run: `echo "${RCT_SKIP_CACHES-}"`, CPU: 1, Memory: gb}
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "1\n", out, "base/ reaches no cache of the home")

	f.file.Env["SMS_URL"] = "${services.sms.url}"
	f.file.Commands["test"] = colonyfile.Command{Run: `echo "${SMS_URL-none} $MODE"`, CPU: 1, Memory: gb}
	_, out, err = f.run(t, "test")
	require.NoError(t, err, "base/ has no mocks nor ports: what names them is left out")
	assert.Equal(t, "none test\n", out)
	f.env.Trusted = false
	_, _, err = f.run(t, "test")
	require.Error(t, err, "an environment lacking one is refused")
}

func TestTheToolsKeepTheirStateInTheHomeOfTheEnvironment(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {
		Run: `echo "$__UNSAFE_EXPO_HOME_DIRECTORY $EXPO_NO_TELEMETRY $MAESTRO_OPTS"; command -v xcodebuild swift; cat "$(command -v xcodebuild)"`,
		CPU: 1, Memory: gb,
	}})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	home := filepath.Join(f.paths.Root, "repos", "acme", "api", "homes", "task_1")
	lines := strings.Split(out, "\n")
	assert.Equal(t, filepath.Join(home, "expo")+" 1 -Duser.home="+filepath.Join(home, "maestro"), lines[0], "never the home, never another environment's")
	shims := filepath.Join(f.paths.Root, "tools", "shims", "acme", "api", "task_1")
	assert.Equal(t, []string{filepath.Join(shims, "xcodebuild"), filepath.Join(shims, "swift")}, lines[1:3],
		"the tools of Apple first, from the tools of the root, which no command writes")
	appleHome := filepath.Join(home, "apple")
	assert.Contains(t, out, "CFFIXED_USER_HOME='"+appleHome+"' exec /usr/bin/xcodebuild \"$@\"",
		"out of a sandbox, xcodebuild keeps the sandboxes of its packages")

	// A link the environment put where Colony once wrote leads it nowhere.
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("kept\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "bin"), 0o750))
	require.NoError(t, os.Symlink(victim, filepath.Join(home, "bin", "xcodebuild")))
	f.runner.Confinement = sandbox{none.New()}
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "kept\n", read(t, victim))
	assert.Contains(t, out, "CFFIXED_USER_HOME='"+appleHome+"' exec /usr/bin/xcodebuild "+
		"-IDEPackageSupportDisableManifestSandbox=YES -IDEPackageSupportDisablePluginExecutionSandbox=YES \"$@\"",
		"inside a sandbox, none of its own")
}

func TestTheEnvironmentsShareTheCompilationCacheOfXcodeAndBaseHasItsOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: `echo "$XCODE_XCCONFIG_FILE"; cat "$XCODE_XCCONFIG_FILE"`, CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, filepath.Join(f.paths.Root, "tools", "xcode", "cache.xcconfig")+"\n"), out)
	assert.Contains(t, out, "COMPILATION_CACHE_CAS_PATH = "+filepath.Join(f.paths.Root, "cache", "xcode-cas")+"\n",
		"one cache for every environment, in the cache of the root")
	assert.Contains(t, out, "COMPILATION_CACHE_LIMIT_SIZE = 5G\n")
	assert.NotContains(t, out, "-disable-sandbox", "out of a sandbox, the macros keep theirs")
	f.env.Trusted = true
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Contains(t, out, "COMPILATION_CACHE_CAS_PATH = "+filepath.Join(f.paths.Root, "cache-trusted", "xcode-cas")+"\n", "base/ apart")

	assert.Contains(t, run.XcodeSettings("/cas", true), "OTHER_SWIFT_FLAGS = $(inherited) -disable-sandbox\n", "inside one, none of their own")
}

func TestTheWorktreesShareTheBuildsOfGo(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: `echo "$GOFLAGS"`, CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "-trimpath\n", out)
	f.file.Env["GOFLAGS"] = "-mod=mod"
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "-mod=mod -trimpath\n", out, "the flags of the repository kept")
	f.file.Env["GOFLAGS"] = "-trimpath -race"
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "-trimpath -race\n", out, "once")

	delete(f.file.Env, "GOFLAGS")
	f.runner.Environ = userEnv{"PATH=/usr/bin:/bin", "GOFLAGS=-tags=integration"}
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "-tags=integration -trimpath\n", out, "the flags of the user kept")
}

func TestPnpmPurgesWithoutAskingAndKeepsItsLockfileFree(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: `echo "$npm_config_ci $npm_config_frozen_lockfile ${CI-none}"`, CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "true false none\n", out, "pnpm in its own mode of CI, its lockfile free to change; the other tools out of CI")
	f.env.Trusted = true
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "true false none\n", out, "base/ too")
	f.file.Env["npm_config_frozen_lockfile"] = "true"
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "true true none\n", out, "the choice of the repository kept")
}

func TestAToolHoldingItsConfigurationHasAHomeOfEachEnvironment(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: `echo "$GRADLE_USER_HOME $CARGO_HOME $CCACHE_BASEDIR $CCACHE_NOHASHDIR"`, CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	home := filepath.Join(f.paths.Root, "repos", "acme", "api", "homes", "task_1")
	assert.Equal(t, filepath.Join(home, "gradle")+" "+filepath.Join(home, "cargo")+" "+f.env.Worktree+" true\n", out,
		"its configuration its own; the paths of its worktree out of the keys of ccache")
	cache := filepath.Join(f.paths.Root, "cache")
	for link, target := range map[string]string{
		"gradle/caches/build-cache-1":            filepath.Join(cache, "gradle", "build-cache-1"),
		"gradle/wrapper/dists":                   filepath.Join(cache, "gradle", "dists"),
		"cargo/registry":                         filepath.Join(cache, "cargo", "registry"),
		"cargo/git":                              filepath.Join(cache, "cargo", "git"),
		"apple/Library/Caches/org.swift.swiftpm": filepath.Join(cache, "swiftpm"),
	} {
		got, err := os.Readlink(filepath.Join(home, link))
		require.NoError(t, err, link)
		assert.Equal(t, target, got, "its caches shared: %s", link)
	}
	_, err = os.Lstat(filepath.Join(home, "gradle", "caches", "modules-2"))
	require.ErrorIs(t, err, os.ErrNotExist, "the dependencies of Gradle are never a link: its scripts in Kotlin compile without them")

	// A home the environment changed is left as it is: Colony follows none of its links.
	require.NoError(t, os.RemoveAll(filepath.Join(home, "cargo")))
	elsewhere := t.TempDir()
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(home, "cargo")))
	_, _, err = f.run(t, "test")
	require.NoError(t, err)
	entries, err := os.ReadDir(elsewhere)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestRustCompilesThroughSccacheSharedByTheWorktrees(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {
		Run: `echo "$RUSTC_WRAPPER|$SCCACHE_DIR|$SCCACHE_BASEDIRS|${SCCACHE_SERVER_PORT-}|${SCCACHE_SERVER_UDS-}"; ` +
			`if [ -n "${SCCACHE_SERVER_UDS-}" ]; then stat -f %Lp "$(dirname "$SCCACHE_SERVER_UDS")"; fi`,
		CPU: 1, Memory: gb,
	}})
	f.file.Toolchain = map[string]string{"rust": "1.91.0"}
	f.toolchains.versions = map[string]string{"rust": "1.91.0"}
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "||||\n", out, "a user without sccache compiles without it")

	bin := t.TempDir()
	sccache := filepath.Join(bin, "sccache")
	require.NoError(t, os.WriteFile(sccache, []byte("#!/bin/sh\necho \"sccache $FAKE_SCCACHE_VERSION\"\n"), 0o700)) //nolint:gosec // a fake sccache
	parts := func(out string) []string {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(out), "\n")
		parts := strings.Split(lines[0], "|")
		require.Len(t, parts, 5)
		return append(parts, lines[1:]...)
	}
	f.runner.Environ = userEnv{"PATH=" + bin + ":/usr/bin:/bin", "FAKE_SCCACHE_VERSION=0.19.0"}
	for _, trusted := range []bool{false, true} {
		f.env.Trusted = trusted
		_, out, err = f.run(t, "test")
		require.NoError(t, err)
		got := parts(out)
		cache := filepath.Join(f.paths.Root, map[bool]string{false: "cache", true: "cache-trusted"}[trusted], "sccache")
		assert.Equal(t, []string{sccache, cache, f.env.Worktree, ""}, got[:4], "no port of the loopback")
		assert.True(t, strings.HasSuffix(got[4], "/server.sock"), "a socket of the run alone: %s", got[4])
		require.Len(t, got, 6)
		assert.Equal(t, "700", got[5], "in a folder its owner alone reaches")
		assert.NoDirExists(t, filepath.Dir(got[4]), "removed once the run ended")
	}

	f.runner.Environ = userEnv{"PATH=" + bin + ":/usr/bin:/bin", "FAKE_SCCACHE_VERSION=0.8.2"}
	f.env.Trusted = false
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	got := parts(out)
	assert.Equal(t, sccache, got[0])
	assert.NotEmpty(t, got[3], "an sccache too old for a socket: a port of the run alone")
	assert.Empty(t, got[4])
	f.env.Trusted = true
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "||||\n", out, "base/ compiles without a server any program of the Mac reaches")

	// Nor through an sccache the user set up for themselves.
	f.file.Commands["wrapper"] = colonyfile.Command{Run: `echo "[${RUSTC_WRAPPER-unset}]"`, CPU: 1, Memory: gb}
	for _, path := range []string{bin + ":/usr/bin:/bin", "/usr/bin:/bin"} {
		f.runner.Environ = userEnv{"PATH=" + path, "FAKE_SCCACHE_VERSION=0.8.2", "RUSTC_WRAPPER=/opt/sccache"}
		_, out, err = f.run(t, "wrapper")
		require.NoError(t, err)
		assert.Equal(t, "[]\n", out, "cargo runs rustc itself in base/: %s", path)
	}
	f.env.Trusted = false
	_, out, err = f.run(t, "wrapper")
	require.NoError(t, err)
	assert.Equal(t, "[/opt/sccache]\n", out, "an environment keeps what the user set")
	f.runner.Environ = userEnv{"PATH=" + bin + ":/usr/bin:/bin", "FAKE_SCCACHE_VERSION=0.8.2"}

	f.env.Trusted = false
	f.file.Toolchain = nil
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "||||\n", out, "only for a repository of rust")
}

func TestTheSocketOfAServerHasAShortPath(t *testing.T) {
	t.Parallel()
	short, err := os.MkdirTemp("/tmp", "colony-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	dir, err := run.SocketDir(short)
	require.NoError(t, err)
	assert.Equal(t, short, filepath.Dir(dir), "under the folder of the root")

	long := filepath.Join(short, strings.Repeat("a", 80))
	dir, err = run.SocketDir(long)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	assert.LessOrEqual(t, len(filepath.Join(dir, "server.sock")), 103, "macOS refuses a longer one")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	entries, err := os.ReadDir(long)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing left in the folder too deep")

	blocked := filepath.Join(short, "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	_, err = run.SocketDir(filepath.Join(blocked, "tmp"))
	require.Error(t, err)
}

func TestGradleReadsTheDependenciesOfBaseAndAndroidKeepsItsHome(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: `echo "$GRADLE_RO_DEP_CACHE|$ANDROID_USER_HOME"`, CPU: 1, Memory: gb}})
	homes := filepath.Join(f.paths.Root, "repos", "acme", "api", "homes")
	f.env.BaseHome = filepath.Join(homes, "base")
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "|"+filepath.Join(homes, "task_1", "android")+"\n", out, "no base/ downloads yet: nothing to read")

	ro := filepath.Join(homes, "base", "gradle", "caches")
	require.NoError(t, os.MkdirAll(filepath.Join(ro, "modules-2"), 0o750))
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, ro+"|"+filepath.Join(homes, "task_1", "android")+"\n", out, "the dependencies base/ downloaded, read first")

	f.env.Trusted = true
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "|"), "base/ reads its own")
}
