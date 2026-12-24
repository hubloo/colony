package userpath_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/internal/toolchain/toolchaintest"
	"github.com/hubloo/colony/internal/toolchain/userpath"
)

// programs are the programs telling the version of each toolchain.
var programs = map[string]string{
	"node": "node", "pnpm": "pnpm", "npm": "npm", "yarn": "yarn", "bun": "bun", "go": "go", "java": "java",
	"ruby": "ruby", "python": "python3", "rust": "rustc", "xcode": "xcodebuild", "maestro": "maestro", "ccache": "ccache",
}

// fake tells the version of the toolchain it is named after, as the real one prints it, from the
// variable FAKE_VERSION_<program>, or from the file .fake-version of its folder; it has none
// without either. A pnpm told not to switch versions leaves that file aside. FAKE_PID makes it
// write its pid there and hang.
const fake = `#!/bin/sh
name=$(basename "$0")
eval "v=\${FAKE_VERSION_$name-}"
[ "$name:$npm_config_manage_package_manager_versions" = pnpm:false ] || { [ -f .fake-version ] && v=$(cat .fake-version); }
[ -n "$FAKE_PID" ] && { echo $$ > "$FAKE_PID"; exec sleep 60; }
[ -n "$v" ] || { echo "$name: broken" >&2; exit 1; }
case $name in
node) printf 'v%s\n' "$v" ;;
go) printf 'go version go%s darwin/arm64\n' "$v" ;;
java) printf 'openjdk version "%s" 2024-10-15\n' "$v" >&2 ;;
ruby) printf 'ruby %s (2024-11-05 revision 75015d4c1f) [arm64-darwin24]\n' "$v" ;;
python3) printf 'Python %s\n' "$v" ;;
rustc) printf 'rustc %s (90b35a623 2024-11-26)\n' "$v" ;;
xcodebuild) printf 'Xcode %s\nBuild version 17C52\n' "$v" ;;
ccache) printf 'ccache version %s\nFeatures: file-storage http-storage\n' "$v" ;;
*) printf '%s\n' "$v" ;;
esac
`

// bin is the folder of the fake programs, one hard link of one script each: macOS assesses a new
// executable the first time it runs, which takes a second.
var bin string

func TestMain(m *testing.M) {
	os.Exit(withFakes(m))
}

func withFakes(m *testing.M) int {
	dir, err := os.MkdirTemp("", "toolchains")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	script := filepath.Join(dir, "fake")
	if err := os.WriteFile(script, []byte(fake), 0o700); err != nil { //nolint:gosec // the fake toolchain
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	bin = filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, program := range programs {
		if err := os.Link(script, filepath.Join(bin, program)); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if err := exec.CommandContext(context.Background(), script).Run(); err == nil {
		_, _ = fmt.Fprintln(os.Stderr, "the fake toolchain tells a version it has not")
		return 1
	}
	return m.Run()
}

// installed is the environment on which the toolchains of versions (name and version) are found.
func installed(versions map[string]string) []string {
	environ := []string{"PATH=" + bin + ":/usr/bin:/bin", "LC_ALL=C"}
	for name, version := range versions {
		environ = append(environ, "FAKE_VERSION_"+programs[name]+"="+version)
	}
	slices.Sort(environ)
	return environ
}

func TestTheContractOfToolchains(t *testing.T) {
	t.Parallel()
	toolchaintest.Run(t, func(t *testing.T, versions map[string]string) (toolchain.Toolchains, []string) {
		t.Helper()
		return userpath.New(), installed(versions)
	})
}

func TestEachToolchainTellsItsVersionItsOwnWay(t *testing.T) {
	t.Parallel()
	versions := map[string]string{
		"node": "24.11.0", "pnpm": "10.33.0", "npm": "11.6.2", "yarn": "4.10.3", "bun": "1.3.1", "go": "1.27.1",
		"java": "17.0.13", "ruby": "3.4.7", "python": "3.13.9", "rust": "1.91.0", "xcode": "26.2",
		"maestro": "2.0.9", "ccache": "4.12.1",
	}
	found, err := userpath.New().Find(t.Context(), t.TempDir(), versions, installed(versions))
	require.NoError(t, err)
	assert.Equal(t, versions, found.Versions)
	assert.Equal(t, installed(versions), found.Environ, "the toolchains of the user are on its PATH already")
}

func TestJavaIsTheOneOfJavaHomeAndAWholeVersionLacksNothing(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "bin"), 0o750))
	require.NoError(t, os.Link(filepath.Join(bin, "java"), filepath.Join(home, "bin", "java")))
	worktree := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(worktree, ".fake-version"), []byte("21"), 0o600))
	environ := append(installed(nil), "JAVA_HOME="+home)
	found, err := userpath.New().Find(t.Context(), worktree, map[string]string{"java": "21.0.0"}, environ)
	require.NoError(t, err, "21 is 21.0.0")
	assert.Equal(t, map[string]string{"java": "21"}, found.Versions, "the version as it is found")

	require.NoError(t, os.Remove(filepath.Join(home, "bin", "java")))
	_, err = userpath.New().Find(t.Context(), worktree, map[string]string{"java": "21.0.0"}, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "Gradle runs the java of JAVA_HOME, not the one of the PATH")
}

func TestAnotherXcodeOfTheMacIsGivenByDeveloperDir(t *testing.T) {
	t.Parallel()
	environ := installed(map[string]string{"xcode": "26.1"})
	tc := userpath.NewWithOptions(userpath.Options{Xcodes: func(context.Context) map[string]string {
		return map[string]string{"26.1": "/Applications/Xcode.app", "26.2": "/Applications/Xcode-26.2.app"}
	}})
	found, err := tc.Find(t.Context(), t.TempDir(), map[string]string{"xcode": "26.2"}, append(environ, "DEVELOPER_DIR=/elsewhere"))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"xcode": "26.2"}, found.Versions)
	assert.Contains(t, found.Environ, "DEVELOPER_DIR=/Applications/Xcode-26.2.app/Contents/Developer")
	assert.NotContains(t, found.Environ, "DEVELOPER_DIR=/elsewhere")

	_, err = tc.Find(t.Context(), t.TempDir(), map[string]string{"xcode": "27.0"}, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain)
	assert.Contains(t, err.Error(), "xcode 27.0 (found 26.1)")
	_, err = userpath.New().Find(t.Context(), t.TempDir(), map[string]string{"xcode": "26.2"}, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "without the Xcodes of the Mac, the selected one alone")
}

func TestTheZephyrSDKTellsItsVersionByItsFolder(t *testing.T) {
	t.Parallel()
	sdk := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(sdk, "sdk_version"), []byte("0.17.4\n"), 0o600))
	found, err := userpath.New().Find(t.Context(), t.TempDir(), map[string]string{"zephyr-sdk": "0.17.4"},
		[]string{"PATH=/usr/bin:/bin", "ZEPHYR_SDK_INSTALL_DIR=" + sdk})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"zephyr-sdk": "0.17.4"}, found.Versions)

	for _, environ := range [][]string{{"PATH=/usr/bin:/bin"}, {"ZEPHYR_SDK_INSTALL_DIR=" + t.TempDir()}} {
		_, err = userpath.New().Find(t.Context(), t.TempDir(), map[string]string{"zephyr-sdk": "0.17.4"}, environ)
		require.ErrorIs(t, err, toolchain.ErrMissingToolchain)
	}
}

func TestAVersionManagerReadsTheFilesOfTheWorktree(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(worktree, ".fake-version"), []byte("24.11.0"), 0o600))
	environ := installed(map[string]string{"node": "22.20.0"})
	found, err := userpath.New().Find(t.Context(), worktree, map[string]string{"node": "24.11.0"}, environ)
	require.NoError(t, err)
	assert.Equal(t, "24.11.0", found.Versions["node"])
	_, err = userpath.New().Find(t.Context(), t.TempDir(), map[string]string{"node": "24.11.0"}, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "another folder, another version")
}

func TestWhatTellsNoVersionIsMissing(t *testing.T) {
	t.Parallel()
	other := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(other, "pnpm"), []byte("not runnable"), 0o600))
	environ := []string{"PATH=relative:" + other + ":" + bin + ":/usr/bin:/bin"}
	_, err := userpath.New().Find(t.Context(), t.TempDir(), map[string]string{"go": "1.27.1", "pnpm": "10.33.0", "deno": "2.5.0"}, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain)
	assert.Contains(t, err.Error(), "deno 2.5.0 (none found), go 1.27.1 (none found), pnpm 10.33.0 (none found)")
	assert.True(t, strings.HasPrefix(err.Error(), "MISSING_TOOLCHAIN: colony.yaml pins "), err.Error())
}

func TestAToolchainThatHangsIsKilledWhenItsCallerGivesUp(t *testing.T) {
	t.Parallel()
	pid := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := userpath.New().Find(ctx, t.TempDir(), map[string]string{"node": "24.11.0"}, append(installed(nil), "FAKE_PID="+pid))
		done <- err
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(pid); return err == nil }, 30*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, toolchain.ErrMissingToolchain)
	case <-time.After(30 * time.Second):
		t.Fatal("the toolchain still runs")
	}
}

// rootOf is a root holding, in a folder of its own, a program of each of programs telling the
// version it is given, and the Root that puts that folder first on the PATH for the versions of
// holds (name and version); it counts each version it is asked for.
func rootOf(t *testing.T, programs map[string]string, holds map[string]string) (toolchain.Root, string, *[]string) {
	t.Helper()
	dir := t.TempDir()
	for program, version := range programs {
		script := "#!/bin/sh\nprintf '%s\\n' '" + version + "'\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, program), []byte(script), 0o700)) //nolint:gosec // the fake toolchain of the root
	}
	var asked []string
	return func(name, version string, environ []string) ([]string, bool) {
		asked = append(asked, name+" "+version)
		if holds[name] != version {
			return nil, false
		}
		out := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool { return strings.HasPrefix(kv, "PATH=") })
		path := ""
		for _, kv := range environ {
			if p, ok := strings.CutPrefix(kv, "PATH="); ok {
				path = p
			}
		}
		return append(out, "PATH="+dir+":"+path), true
	}, dir, &asked
}

func TestAVersionTheUserLacksRunsFromTheRootWhenItHoldsIt(t *testing.T) {
	t.Parallel()
	root, dir, asked := rootOf(t, map[string]string{"bun": "1.4.5"}, map[string]string{"bun": "1.4.5"})
	tc := userpath.NewWithOptions(userpath.Options{Root: root})
	environ := installed(map[string]string{"bun": "1.3.11", "node": "24.11.0"})

	found, err := tc.Find(t.Context(), t.TempDir(), map[string]string{"bun": "1.4.5", "node": "24.11.0"}, environ)

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"bun": "1.4.5", "node": "24.11.0"}, found.Versions, "the version the command runs")
	assert.Contains(t, found.Environ, "PATH="+dir+":"+bin+":/usr/bin:/bin", "the root's first on the PATH")
	assert.Equal(t, []string{"bun 1.4.5"}, *asked, "the user's node is the one it runs")

	found, err = tc.Find(t.Context(), t.TempDir(), map[string]string{"bun": "1.3.11"}, environ)
	require.NoError(t, err)
	assert.Equal(t, environ, found.Environ, "the user's own version runs as it is")
	assert.Equal(t, []string{"bun 1.4.5"}, *asked, "the root not asked for a version the user has")
}

func TestAPnpmThatSwitchesVersionsGivesWayToTheRoots(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(worktree, ".fake-version"), []byte("10.33.0"), 0o600))
	pinned := map[string]string{"pnpm": "10.33.0"}
	environ := installed(map[string]string{"pnpm": "12.30.1"})

	root, dir, _ := rootOf(t, pinned, pinned)
	found, err := userpath.NewWithOptions(userpath.Options{Root: root}).Find(t.Context(), worktree, pinned, environ)
	require.NoError(t, err)
	assert.Equal(t, pinned, found.Versions)
	assert.Contains(t, found.Environ, "PATH="+dir+":"+bin+":/usr/bin:/bin", "the root's, which every folder of the worktree runs")
	assert.NotContains(t, strings.Join(found.Environ, "\n"), "npm_config_manage_package_manager_versions",
		"a package that names another pnpm still gets it")

	empty, _, _ := rootOf(t, nil, nil)
	for _, tc := range []toolchain.Toolchains{userpath.New(), userpath.NewWithOptions(userpath.Options{Root: empty})} {
		found, err = tc.Find(t.Context(), worktree, pinned, environ)
		require.NoError(t, err, "without the root's, the pnpm that switches to the pinned one does")
		assert.Equal(t, pinned, found.Versions)
		assert.Equal(t, environ, found.Environ)
	}

	_, err = userpath.New().Find(t.Context(), t.TempDir(), pinned, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "a folder that names no pnpm")
	assert.Contains(t, err.Error(), "pnpm 10.33.0 (found 12.30.1)")
}

func TestAVersionNeitherTheUserNorTheRootHasIsMissing(t *testing.T) {
	t.Parallel()
	root, _, _ := rootOf(t, map[string]string{"bun": "1.4.4"}, map[string]string{"bun": "1.4.5"})
	tc := userpath.NewWithOptions(userpath.Options{Root: root})
	environ := installed(map[string]string{"bun": "1.3.11"})

	_, err := tc.Find(t.Context(), t.TempDir(), map[string]string{"bun": "1.4.6"}, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain)
	assert.Contains(t, err.Error(), "bun 1.4.6 (found 1.3.11)")
	assert.Contains(t, err.Error(), "colony doctor --fix installs them once install.toolchains of machine.yaml wants them")

	_, err = tc.Find(t.Context(), t.TempDir(), map[string]string{"bun": "1.4.5"}, environ)
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "a folder of the root that runs another version")
	assert.Contains(t, err.Error(), "bun 1.4.5 (found 1.4.4)")
}

func TestTheRootsFolderShadowingAnotherToolchainOfTheUserIsSaid(t *testing.T) {
	t.Parallel()
	root, _, _ := rootOf(t, map[string]string{"node": "24.11.0", "npm": "11.0.0"}, map[string]string{"node": "24.11.0"})
	tc := userpath.NewWithOptions(userpath.Options{Root: root})
	environ := installed(map[string]string{"node": "22.20.0", "npm": "11.6.2"})

	_, err := tc.Find(t.Context(), t.TempDir(), map[string]string{"node": "24.11.0", "npm": "11.6.2"}, environ)

	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "the npm the command would run is the root's")
	assert.Contains(t, err.Error(), "npm 11.6.2 (found 11.0.0)")
	assert.NotContains(t, err.Error(), "node")
}
