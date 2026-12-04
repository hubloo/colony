package run

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// toolCaches are the caches of the tools the commands run, each by the variable that moves it:
// under the cache of the root, one per tool, shared by every repository and environment of the
// Mac, base/ apart. A tool whose folder holds its configuration besides its caches (Gradle, cargo,
// SwiftPM) has a home of each environment instead, linking to its caches alone (toolHome).
var toolCaches = []struct{ variable, dir string }{
	{"GOCACHE", "go-build"},
	{"GOMODCACHE", "go-mod"},
	{"GOLANGCI_LINT_CACHE", "golangci-lint"},
	// The store and the cache of pnpm.
	{"npm_config_store_dir", "pnpm-store"},
	{"npm_config_cache_dir", "pnpm-cache"},
	// The install scripts of packages (prebuild-install, node-gyp) read the cache of npm and the
	// headers of node from these.
	{"npm_config_cache", "npm"},
	{"npm_config_devdir", "node-gyp"},
	{"COREPACK_HOME", "corepack"},
	{"BUN_INSTALL_CACHE_DIR", "bun"},
	{"DENO_DIR", "deno"},
	{"PLAYWRIGHT_BROWSERS_PATH", "ms-playwright"},
	{"UV_CACHE_DIR", "uv"},
	{"PIP_CACHE_DIR", "pip"},
	{"CP_HOME_DIR", "cocoapods"},
	{"CP_CACHE_DIR", "cocoapods-cache"},
	{"XDG_CACHE_HOME", "xdg"},
	// The tools React Native fetches (its DevTools) through DotSlash.
	{"DOTSLASH_CACHE", "dotslash"},
	{"CCACHE_DIR", "ccache"},
	{"BUF_CACHE_DIR", "buf"},
	{"CYPRESS_CACHE_FOLDER", "cypress"},
	{"PUPPETEER_CACHE_DIR", "puppeteer"},
}

// CacheEnv is the environment moving the caches of the tools under cache, a cache of the root.
func CacheEnv(cache string) []string {
	environ := make([]string, 0, len(toolCaches))
	for _, c := range toolCaches {
		environ = append(environ, c.variable+"="+filepath.Join(cache, c.dir))
	}
	return environ
}

// XcodeCacheLimit is COMPILATION_CACHE_LIMIT_SIZE: at the end of a build past it, Xcode starts
// the cache again, and removes the previous one once no build holds it open, so that the cache
// stays near twice it while the builds pause now and then. Without it, Xcode lets the cache take
// half the free space of the volume.
const XcodeCacheLimit = "5G"

// XcodeSettings turns the compilation cache of Xcode on, for Swift and Clang, in cas, bounded by
// XcodeCacheLimit: xcodebuild reads them (XCODE_XCCONFIG_FILE) for every target it builds, and
// keeps the outputs of its compilations keyed by their inputs with the paths of the worktree
// mapped away: a worktree builds what another built already from the cache, not again. Inside a
// sandbox, the compiler runs the plugins of the macros of Swift (#Preview) without their own,
// which macOS refuses inside another: the command is the sandbox.
func XcodeSettings(cas string, sandboxed bool) string {
	settings := "// Written by Colony: the compilation cache of Xcode its builds share.\n" +
		"COMPILATION_CACHE_ENABLE_CACHING = YES\n"
	if sandboxed {
		settings += "OTHER_SWIFT_FLAGS = $(inherited) -disable-sandbox\n"
	}
	return settings +
		"SWIFT_ENABLE_PREFIX_MAPPING = YES\n" +
		"CLANG_ENABLE_PREFIX_MAPPING = YES\n" +
		"COMPILATION_CACHE_CAS_PATH = " + cas + "\n" +
		"COMPILATION_CACHE_LIMIT_SIZE = " + XcodeCacheLimit + "\n"
}

// appleShim runs a tool of Apple in the home of the environment: SwiftPM and Xcode keep their
// caches and the simulators of Interface Builder where Foundation says the home is
// (CFFIXED_USER_HOME), never in the home of the user, which every environment and base/ would
// share.
const appleShim = `#!/bin/sh
# Written by Colony for each run: %[2]s in the home of the environment.
CFFIXED_USER_HOME='%[1]s' exec /usr/bin/%[2]s%[3]s "$@"
`

// appleShims writes the shims of xcodebuild and swift, running them in home, into dir, under the
// tools of the root, which the commands read and never write: written by Colony, they never go
// through a path a command may have made a link. Inside a sandbox, xcodebuild gets the sandboxes
// of packages off for that call: macOS applies none inside another. It gives dir, first on the
// PATH of the commands.
func appleShims(dir, home string, sandboxed bool) (string, error) {
	quoted := strings.ReplaceAll(home, "'", `'\''`)
	xcodebuild := ""
	if sandboxed {
		xcodebuild = " -IDEPackageSupportDisableManifestSandbox=YES -IDEPackageSupportDisablePluginExecutionSandbox=YES"
	}
	for tool, flags := range map[string]string{"xcodebuild": xcodebuild, "swift": ""} {
		if err := writeAside(filepath.Join(dir, tool), fmt.Sprintf(appleShim, quoted, tool, flags)); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// writeAside writes a file of the tools, readable and runnable by the commands: aside first, then
// renamed into place, which never follows a link and never shows a run half a file.
func writeAside(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // tools every command reads
		return fmt.Errorf("tools: %w", err)
	}
	if kept, err := os.ReadFile(path); err == nil && string(kept) == content { //nolint:gosec // a file of the tools
		return nil
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-")
	if err != nil {
		return fmt.Errorf("tools: %w", err)
	}
	_, werr := tmp.WriteString(content)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr, os.Chmod(tmp.Name(), 0o755)); err != nil { //nolint:gosec // a script the commands run
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("tools: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("tools: %w", err)
	}
	return nil
}

// withTrimpath adds -trimpath to the flags of Go of environ, the repository's kept: without it the
// folder of a package is in the key of its build and its tests in the cache of Go, and each
// worktree compiles and tests every package again; with it, the environments of a Mac share them.
func withTrimpath(environ []string) []string {
	for i := len(environ) - 1; i >= 0; i-- {
		if flags, ok := strings.CutPrefix(environ[i], "GOFLAGS="); ok {
			if !slices.Contains(strings.Fields(flags), "-trimpath") {
				environ[i] = strings.TrimSpace("GOFLAGS=" + flags + " -trimpath")
			}
			return environ
		}
	}
	return append(environ, "GOFLAGS=-trimpath")
}

// withPathFirst is environ with dir first on its PATH.
func withPathFirst(environ []string, dir string) []string {
	out := slices.Clone(environ)
	for i := len(out) - 1; i >= 0; i-- {
		if path, ok := strings.CutPrefix(out[i], "PATH="); ok {
			out[i] = "PATH=" + dir + string(os.PathListSeparator) + path
			return out
		}
	}
	return append(out, "PATH="+dir+string(os.PathListSeparator)+"/usr/bin:/bin:/usr/sbin:/sbin")
}

// toolHome makes the home of a tool of an environment once (home/name), with a link to a shared
// cache for each of links (relative to it). The home of the environment is its commands' to
// write: Colony makes it through an os.Root, and leaves one that exists as it is, so that no link
// a command made leads Colony out of it.
func toolHome(home, name string, links map[string]string) error {
	if err := os.MkdirAll(home, 0o750); err != nil {
		return fmt.Errorf("home of %s: %w", name, err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return fmt.Errorf("home of %s: %w", name, err)
	}
	defer func() { _ = root.Close() }()
	if _, err := root.Lstat(name); err == nil {
		return nil
	}
	for rel, target := range links {
		if err := os.MkdirAll(target, 0o750); err != nil {
			return fmt.Errorf("home of %s: %w", name, err)
		}
		link := filepath.Join(name, rel)
		if err := root.MkdirAll(filepath.Dir(link), 0o750); err != nil {
			return fmt.Errorf("home of %s: %w", name, err)
		}
		if err := root.Symlink(target, link); err != nil {
			return fmt.Errorf("home of %s: %w", name, err)
		}
	}
	return nil
}

// sccacheUDS is the first version of sccache whose server listens on a Unix socket
// (SCCACHE_SERVER_UDS).
var sccacheUDS = [3]int{0, 9, 0}

const (
	// sccacheTimeout bounds sccache telling its version.
	sccacheTimeout = 30 * time.Second
	// maxSocketPath bounds the path of a Unix socket on macOS (sun_path holds 104 bytes with its
	// NUL).
	maxSocketPath = 103
)

var sccacheVersion = regexp.MustCompile(`sccache (\d+)\.(\d+)\.(\d+)`)

// sccache shares the compilations of rust between the worktrees, when the user has it: rustc runs
// through it, its cache in the cache of the root (base/'s apart), the worktree as its base so
// that its keys hold none of its paths. Its server is the run's alone and stops with it (it
// leaves its group: strays): it listens on a Unix socket in a folder of its own under temp, which
// release removes once the run ended. An sccache too old for a socket listens on a port of the
// loopback, which any program of the Mac reaches: base/, whose builds every environment is
// given, compiles without it, nor without one at all, through no sccache the user set up for
// themselves (an empty RUSTC_WRAPPER: cargo runs rustc itself).
func sccache(ctx context.Context, environ []string, cache, worktree, temp string, trusted bool) (vars []string, release func(), err error) {
	release = func() {}
	none := []string(nil)
	if trusted {
		none = []string{"RUSTC_WRAPPER="}
	}
	bin, ok := lookPath("sccache", environ)
	if !ok {
		return none, release, nil
	}
	vars = []string{
		"RUSTC_WRAPPER=" + bin,
		"SCCACHE_DIR=" + filepath.Join(cache, "sccache"),
		"SCCACHE_BASEDIRS=" + worktree,
		"SCCACHE_IDLE_TIMEOUT=0",
	}
	if unixSocket(ctx, bin, environ) {
		dir, err := socketDir(temp)
		if err != nil {
			return nil, release, fmt.Errorf("sccache: %w", err)
		}
		return append(vars, "SCCACHE_SERVER_UDS="+filepath.Join(dir, "server.sock")), func() { _ = os.RemoveAll(dir) }, nil
	}
	if trusted {
		return none, release, nil
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, release, fmt.Errorf("sccache: %w", err)
	}
	port := l.Addr().(*net.TCPAddr).Port //nolint:forcetypeassert // a listener of tcp
	_ = l.Close()
	return append(vars, "SCCACHE_SERVER_PORT="+strconv.Itoa(port)), release, nil
}

// unixSocket says whether the sccache bin, run with environ, listens on a Unix socket when asked.
func unixSocket(ctx context.Context, bin string, environ []string) bool {
	ctx, cancel := context.WithTimeout(ctx, sccacheTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version") //nolint:gosec // the sccache of the user
	cmd.Env = environ
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	m := sccacheVersion.FindSubmatch(out)
	if err != nil || m == nil {
		return false
	}
	var version [3]int
	for i := range version {
		version[i], _ = strconv.Atoi(string(m[i+1]))
	}
	return slices.Compare(version[:], sccacheUDS[:]) >= 0
}

// socketDir makes a folder of its own for the socket of a server, readable by its owner alone:
// under temp, or under /tmp when the path of the socket would be too long for macOS.
func socketDir(temp string) (string, error) {
	if err := os.MkdirAll(temp, 0o700); err != nil {
		return "", fmt.Errorf("the folder of a socket: %w", err)
	}
	dir, err := os.MkdirTemp(temp, "sccache-")
	if err != nil {
		return "", fmt.Errorf("the folder of a socket: %w", err)
	}
	if len(filepath.Join(dir, "server.sock")) <= maxSocketPath {
		return dir, nil
	}
	_ = os.Remove(dir)
	dir, err = os.MkdirTemp("/tmp", "colony-sccache-")
	if err != nil {
		return "", fmt.Errorf("the folder of a socket: %w", err)
	}
	return dir, nil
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

// getenv is the last value of key in environ, as a command started with it reads it.
func getenv(environ []string, key string) (string, bool) {
	for i := len(environ) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(environ[i], "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

// exists tells whether path is on the disk.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
