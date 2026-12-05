// Package mise installs the versions of the toolchains the user lacks with the mise of the root:
// its program linked from tools/bin, its data under tools/mise (each version in
// tools/mise/installs/<toolchain>/<version>), rust through rustup in tools/rustup and
// tools/cargo; never the home of the user.
package mise

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/tool"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Layout are the folders of mise under the root.
type Layout struct {
	// Root is the root of Colony: mise looks for no setting above it.
	Root string
	// Tools is the folder of the tools of the root.
	Tools string
	// Cache is the folder of the caches of the root.
	Cache string
}

// Program is the mise of the root, as the catalog of tools links it.
func (l Layout) Program() string { return filepath.Join(l.Tools, "bin", "mise") }

// Data is the folder of the toolchains mise installed and of its own state.
func (l Layout) Data() string { return filepath.Join(l.Tools, "mise") }

// Installs holds the versions of a toolchain mise installed.
func (l Layout) Installs(name string) string { return filepath.Join(l.Data(), "installs", name) }

// Rustup is the home of rustup, which holds the versions of rust.
func (l Layout) Rustup() string { return filepath.Join(l.Tools, "rustup") }

// Cargo is the home of cargo, which holds the proxies of rustup.
func (l Layout) Cargo() string { return filepath.Join(l.Tools, "cargo") }

// state is the folder of the state of mise, where it marks an install that has not finished.
func (l Layout) state() string { return filepath.Join(l.Data(), "state") }

// cache is the folder of the downloads of mise, where an older mise marked an install that had
// not finished.
func (l Layout) cache() string { return filepath.Join(l.Cache, "mise") }

// Environ is what runs mise on the toolchains of the root: its data, its settings, its cache and
// the homes of rust under the root, never the home of the user, and no setting looked for above
// the root.
func (l Layout) Environ() []string {
	config := filepath.Join(l.Data(), "config")
	return []string{
		"MISE_CEILING_PATHS=" + l.Root,
		"MISE_DATA_DIR=" + l.Data(),
		"MISE_CONFIG_DIR=" + config,
		"MISE_GLOBAL_CONFIG_FILE=" + filepath.Join(config, "config.toml"),
		"MISE_CACHE_DIR=" + l.cache(),
		"MISE_STATE_DIR=" + l.state(),
		"MISE_YES=1",
		"RUSTUP_HOME=" + l.Rustup(),
		"CARGO_HOME=" + l.Cargo(),
	}
}

type mise struct {
	layout  Layout
	environ []string
}

// NewToolchains installs and finds the toolchains of the root with its mise, run with environ
// (PATH, HOME) and the variables of Layout.Environ.
func NewToolchains(layout Layout, environ []string) tool.Toolchains {
	return &mise{layout: layout, environ: environ}
}

// version matches the name of a folder of a version: 24.11.0, or 21.0.2+13.0.LTS with its build.
var version = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?`)

// Find is the folder of a version, or of the version with its build (java 21.0.2 is
// 21.0.2+13.0.LTS), installed whole.
func (m *mise) Find(name, v string) (string, bool) {
	if m.complete(name, v) {
		return filepath.Join(m.layout.Installs(name), v), true
	}
	builds, _ := filepath.Glob(filepath.Join(m.layout.Installs(name), globEscape(v)+"+*"))
	for i := len(builds) - 1; i >= 0; i-- {
		if m.complete(name, filepath.Base(builds[i])) {
			return builds[i], true
		}
	}
	return "", false
}

// complete says whether the folder entry of a toolchain holds a version installed whole: a
// folder, or a link out of the folder of the toolchain (rust: to the cargo of the root), that
// holds something, and whose install mise has not marked as unfinished. A link within the folder
// of the toolchain (24 to 24.11.0) is an alias, not a version.
func (m *mise) complete(name, entry string) bool {
	path := filepath.Join(m.layout.Installs(name), entry)
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil || !filepath.IsAbs(target) {
			return false
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, marker := range []string{
		filepath.Join(m.layout.state(), "incomplete-installs", name, entry, "incomplete"),
		filepath.Join(m.layout.cache(), name, entry, "incomplete"),
	} {
		if _, err := os.Lstat(marker); err == nil {
			return false
		}
	}
	return true
}

// Installed reads the versions installed whole under tools/mise/installs, a version with its
// build as its version.
func (m *mise) Installed() map[string][]string {
	installed := map[string][]string{}
	names, err := os.ReadDir(filepath.Join(m.layout.Data(), "installs"))
	if err != nil {
		return installed
	}
	for _, name := range names {
		if !name.IsDir() || strings.HasPrefix(name.Name(), ".") {
			continue
		}
		entries, err := os.ReadDir(m.layout.Installs(name.Name()))
		if err != nil {
			continue
		}
		var versions []string
		for _, e := range entries {
			if version.MatchString(e.Name()) && m.complete(name.Name(), e.Name()) {
				v, _, _ := strings.Cut(e.Name(), "+")
				versions = append(versions, v)
			}
		}
		if len(versions) > 0 {
			slices.Sort(versions)
			installed[name.Name()] = slices.Compact(versions)
		}
	}
	return installed
}

// Install runs `mise install <name>@<version>`; over an install that never finished, with
// --force, so that mise makes it again whole.
func (m *mise) Install(ctx context.Context, name, v string) error {
	if _, ok := m.Find(name, v); ok {
		return nil
	}
	if _, err := os.Stat(m.layout.Program()); err != nil {
		return fmt.Errorf("%w: %s %s: mise is not in the tools of the root (%s): colony doctor --fix installs it",
			tool.ErrToolchain, name, v, m.layout.Program())
	}
	args := []string{"install"}
	if _, err := os.Lstat(filepath.Join(m.layout.Installs(name), v)); err == nil {
		args = append(args, "--force")
	}
	args = append(args, name+"@"+v)
	// mise reads the settings of the folder it runs in and of those above it, and runs their
	// templates: it runs in its own folder of the root, never in the one of whoever runs Colony,
	// and with none of their variables of mise or rust.
	if err := os.MkdirAll(m.layout.Data(), 0o755); err != nil { //nolint:gosec // toolchains every command reads
		return fmt.Errorf("%w: %s %s: %w", tool.ErrToolchain, name, v, err)
	}
	cmd := exec.CommandContext(ctx, m.layout.Program(), args...) //nolint:gosec // the mise of the root, no shell
	cmd.Dir = m.layout.Data()
	cmd.Env = append(withoutOwnSettings(m.environ), m.layout.Environ()...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s %s: %w: %s", tool.ErrToolchain, name, v, err, lastLines(string(out), 5))
	}
	if _, ok := m.Find(name, v); !ok {
		return fmt.Errorf("%w: %s %s: mise installed nothing whole in %s", tool.ErrToolchain, name, v, m.layout.Installs(name))
	}
	return nil
}

// withoutOwnSettings is environ without the variables that choose what mise and rustup install
// or where: those of the user would shape the toolchains every environment shares.
func withoutOwnSettings(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		return strings.HasPrefix(kv, "MISE_") || strings.HasPrefix(kv, "RUSTUP_") || strings.HasPrefix(kv, "CARGO_")
	})
}

// lastLines is the end of the output of a program, where it says why it failed.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func globEscape(s string) string {
	return strings.NewReplacer("*", `\*`, "?", `\?`, "[", `\[`, `\`, `\\`).Replace(s)
}

// ForRoot installs the toolchains with the mise of the root of paths, run with the environment of
// Colony (its PATH, its HOME).
func ForRoot(paths machine.Paths) tool.Toolchains {
	return NewToolchains(Layout{Root: paths.Root, Tools: paths.Tools(), Cache: paths.Cache()}, config.Environ())
}

// Root runs the toolchains the mise of layout installed: the folder of the programs of a version
// first on the PATH (its bin, or the folder itself: pnpm), JAVA_HOME for java, RUSTUP_HOME and
// RUSTUP_TOOLCHAIN for rust, whose programs are the proxies of rustup in the cargo of the root.
// CARGO_HOME stays the one of the command: cargo writes its downloads there, never in the tools
// of the root.
func Root(layout Layout) toolchain.Root {
	m := &mise{layout: layout}
	return func(name, v string, environ []string) ([]string, bool) {
		dir, ok := m.Find(name, v)
		if !ok {
			return nil, false
		}
		bin := filepath.Join(dir, "bin")
		if info, err := os.Stat(bin); err != nil || !info.IsDir() {
			bin = dir
		}
		out := pathFirst(environ, bin)
		switch name {
		case "java":
			out = setenv(out, "JAVA_HOME", dir)
		case "rust":
			out = setenv(setenv(out, "RUSTUP_HOME", layout.Rustup()), "RUSTUP_TOOLCHAIN", v)
		}
		return out, true
	}
}

// RootOf runs the toolchains the mise of the root of paths installed.
func RootOf(paths machine.Paths) toolchain.Root {
	return Root(Layout{Root: paths.Root, Tools: paths.Tools(), Cache: paths.Cache()})
}

// pathFirst is environ with dir first on its PATH.
func pathFirst(environ []string, dir string) []string {
	if path := getenv(environ, "PATH"); path != "" {
		dir += string(os.PathListSeparator) + path
	}
	return setenv(environ, "PATH", dir)
}

// getenv is the value of key in environ, the last one when it is set twice, as exec runs it.
func getenv(environ []string, key string) string {
	for i := len(environ) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(environ[i], key+"="); ok {
			return value
		}
	}
	return ""
}

// setenv is environ with key set to value, in place of any value it had.
func setenv(environ []string, key, value string) []string {
	out := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool { return strings.HasPrefix(kv, key+"=") })
	return append(out, key+"="+value)
}
