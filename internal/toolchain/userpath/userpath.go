// Package userpath finds the toolchains of the commands as they run them: each pinned toolchain
// tells its version (go version, node --version…) in the environment of the user and the worktree
// of the command, which a version manager reading the files of the worktree (mise, rustup, the
// toolchain line of go.mod) follows too. A version the user's is not runs from the root of Colony
// when the root holds it (Options.Root). Colony installs nothing here.
package userpath

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hubloo/colony/internal/toolchain"
)

const (
	// probeTimeout bounds a toolchain telling its version: one that starts a JVM (maestro) takes
	// a few seconds on a busy Mac.
	probeTimeout = 30 * time.Second
	// probeWaitDelay bounds the wait for the output of a toolchain once it exited or was killed.
	probeWaitDelay = time.Second
	// maxProbeOutput bounds what a toolchain may print while telling its version.
	maxProbeOutput = 64 << 10
	// pnpmSwitch set to false makes pnpm tell its own version. Otherwise it runs, and tells, the
	// one packageManager names, but only in the folders whose package.json names one: a package
	// with a lockfile of its own would get the pnpm of the user, whatever colony.yaml pins.
	pnpmSwitch = "npm_config_manage_package_manager_versions"
)

// probe is how a toolchain tells its version: a command and the pattern of the version in what
// it prints, its first group.
type probe struct {
	argv    []string
	pattern *regexp.Regexp
}

var anyVersion = regexp.MustCompile(`(\d+(?:\.\d+)+)`)

// probes are the toolchains Colony knows (colonyfile validates the names of toolchain:).
var probes = map[string]probe{
	"node":    {argv: []string{"node", "--version"}},
	"pnpm":    {argv: []string{"pnpm", "--version"}},
	"npm":     {argv: []string{"npm", "--version"}},
	"yarn":    {argv: []string{"yarn", "--version"}},
	"bun":     {argv: []string{"bun", "--version"}},
	"go":      {argv: []string{"go", "version"}, pattern: regexp.MustCompile(`go(\d+(?:\.\d+)+)`)},
	"java":    {argv: []string{"java", "-version"}, pattern: regexp.MustCompile(`version "([0-9][^"]*)"`)},
	"ruby":    {argv: []string{"ruby", "--version"}},
	"python":  {argv: []string{"python3", "--version"}},
	"rust":    {argv: []string{"rustc", "--version"}},
	"xcode":   {argv: []string{"xcodebuild", "-version"}, pattern: regexp.MustCompile(`Xcode (\d+(?:\.\d+)+)`)},
	"maestro": {argv: []string{"maestro", "--version"}},
	"ccache":  {argv: []string{"ccache", "--version"}},
}

// Options tune the Toolchains.
type Options struct {
	// Xcodes gives the apps of the versions of Xcode the Mac holds, by version, for a version the
	// selected Xcode is not; nil looks at the selected one alone.
	Xcodes func(ctx context.Context) map[string]string
	// Root runs the versions Colony installed under its root, for a version the user's is not;
	// nil looks at the user's alone.
	Root toolchain.Root
}

type userPath struct {
	xcodes func(ctx context.Context) map[string]string
	root   toolchain.Root
}

// New returns the Toolchains of the user.
func New() toolchain.Toolchains { return NewWithOptions(Options{}) }

// NewWithOptions is New tuned by opts.
func NewWithOptions(opts Options) toolchain.Toolchains {
	return &userPath{xcodes: opts.Xcodes, root: opts.Root}
}

func (u *userPath) Find(ctx context.Context, dir string, pinned map[string]string, environ []string) (toolchain.Found, error) {
	found := toolchain.Found{Environ: slices.Clone(environ), Versions: map[string]string{}}
	names := slices.Sorted(maps.Keys(pinned))
	versions := versionsOf(ctx, dir, names, setenv(environ, pnpmSwitch, "false"))
	again := false
	for i, name := range names {
		want := pinned[name]
		if same(versions[i], want) || name == "xcode" {
			continue
		}
		// A pnpm of another version may still switch to the pinned one in dir.
		again = again || name == "pnpm"
		if u.root == nil {
			continue
		}
		if withRoot, ok := u.root(name, want, found.Environ); ok {
			found.Environ, again = withRoot, true
		}
	}
	if again {
		// The folders of the root first on the PATH may hold another program of a toolchain the
		// user's gave (node holds npm): each tells its version again, as the command runs it.
		versions = versionsOf(ctx, dir, names, found.Environ)
	}
	var missing []string
	for i, name := range names {
		want, got := pinned[name], versions[i]
		if name == "xcode" && !same(got, want) {
			if app, ok := u.xcode(ctx, want); ok {
				// Another Xcode of the Mac: the tools of Apple find it from DEVELOPER_DIR.
				found.Environ = setenv(found.Environ, "DEVELOPER_DIR", filepath.Join(app, "Contents", "Developer"))
				got = want
			}
		}
		switch {
		case same(got, want):
			found.Versions[name] = got
		case got == "":
			missing = append(missing, fmt.Sprintf("%s %s (none found)", name, want))
		default:
			missing = append(missing, fmt.Sprintf("%s %s (found %s)", name, want, got))
		}
	}
	if len(missing) > 0 {
		return toolchain.Found{}, fmt.Errorf("%w: colony.yaml pins %s, which neither your user nor the root of Colony has: "+
			"colony doctor --fix installs them once install.toolchains of machine.yaml wants them, or change the pins",
			toolchain.ErrMissingToolchain, strings.Join(missing, ", "))
	}
	return found, nil
}

// versionsOf are the versions of the toolchains of names a command run in dir with environ runs,
// each told at once.
func versionsOf(ctx context.Context, dir string, names []string, environ []string) []string {
	versions := make([]string, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { versions[i] = version(ctx, dir, name, environ) })
	}
	wg.Wait()
	return versions
}

// xcode is the app of a version of Xcode the Mac holds.
func (u *userPath) xcode(ctx context.Context, version string) (string, bool) {
	if u.xcodes == nil {
		return "", false
	}
	for v, app := range u.xcodes(ctx) {
		if same(v, version) {
			return app, true
		}
	}
	return "", false
}

// version is the version of a toolchain a command run in dir with environ runs; empty when it
// has none or does not tell.
func version(ctx context.Context, dir, name string, environ []string) string {
	if name == "zephyr-sdk" {
		// An SDK, no program: its folder says its version.
		sdk, ok := getenv(environ, "ZEPHYR_SDK_INSTALL_DIR")
		if !ok {
			return ""
		}
		data, err := os.ReadFile(filepath.Join(sdk, "sdk_version")) //nolint:gosec // the SDK the user points at
		if err != nil {
			return ""
		}
		return anyVersion.FindString(string(data))
	}
	p, ok := probes[name]
	if !ok {
		return ""
	}
	program := ""
	if home, ok := getenv(environ, "JAVA_HOME"); ok && name == "java" && home != "" {
		// Gradle and the Android tools run the java of JAVA_HOME, not the one of the PATH.
		program = filepath.Join(home, "bin", "java")
	} else if program, ok = lookPath(p.argv[0], environ); !ok {
		return ""
	}
	out := run(ctx, dir, environ, program, p.argv[1:])
	pattern := p.pattern
	if pattern == nil {
		pattern = anyVersion
	}
	m := pattern.FindSubmatch(out)
	if m == nil {
		return ""
	}
	return string(m[1])
}

// run runs a program telling its version, in its own process group killed with it, and returns
// what it printed on its outputs, whether it succeeded or not.
func run(ctx context.Context, dir string, environ []string, program string, args []string) []byte {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // a toolchain the repository pins
	cmd.Dir = dir
	cmd.Env = environ
	out := &capped{max: maxProbeOutput}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = probeWaitDelay
	_ = cmd.Run()
	return out.buf.Bytes()
}

// lookPath finds a program on the PATH of environ, not the one of the service.
func lookPath(name string, environ []string) (string, bool) {
	path, _ := getenv(environ, "PATH")
	for dir := range strings.SplitSeq(path, string(os.PathListSeparator)) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, true
		}
	}
	return "", false
}

// same says whether two versions are the same, a missing part being zero: java 21 is 21.0.0.
func same(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return slices.Equal(parts(a), parts(b))
}

func parts(v string) []string {
	p := strings.Split(strings.TrimPrefix(v, "v"), ".")
	for len(p) < 3 {
		p = append(p, "0")
	}
	return p
}

func getenv(environ []string, key string) (string, bool) {
	for i := len(environ) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(environ[i], "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

// setenv is environ with key set to value, in place of any value it had.
func setenv(environ []string, key, value string) []string {
	out := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool { return strings.HasPrefix(kv, key+"=") })
	return append(out, key+"="+value)
}

// capped keeps what is written to it up to max bytes, and drops the rest without failing the
// writer.
type capped struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
