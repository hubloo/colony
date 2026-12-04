// Package archive installs the tools of a catalog from the archives of their releases: each is
// downloaded into a folder of its own under the tools of the root, never more than its pinned
// size, checked against its checksum before anything is unpacked, renamed into
// tools/<name>/<version>, then linked from tools/bin, every step that a command may see done by a
// rename.
package archive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/tool"
	"github.com/hubloo/colony/pkg/kit/config"
)

// The programs of macOS that unpack the archives, never those of the PATH (a GNU tar).
const (
	tarProgram   = "/usr/bin/tar"
	dittoProgram = "/usr/bin/ditto"
)

// Options are what the installs run with.
type Options struct {
	// HTTP downloads the archives; nil is http.DefaultClient.
	HTTP *http.Client
	// Environ is the environment tar and ditto run with; nil is the one of Colony.
	Environ []string
	// Catalog replaces the catalog of tools; nil is tool.Catalog.
	Catalog map[string]tool.Tool
}

type archive struct {
	tools   string
	http    *http.Client
	environ []string
	catalog map[string]tool.Tool
	// tar and ditto are the programs that unpack the archives.
	tar, ditto string
	// made is when the Tools were made: a folder of a download older than it is one an install
	// that never finished left.
	made time.Time
}

// NewTools installs the tools of a catalog into the folder tools (the tools of the root). Its
// caller holds the tools while it installs, so that no other install runs on them.
func NewTools(tools string, o Options) tool.Tools {
	a := &archive{
		tools: tools, http: o.HTTP, environ: o.Environ, catalog: o.Catalog,
		tar: tarProgram, ditto: dittoProgram, made: time.Now(),
	}
	if a.http == nil {
		a.http = http.DefaultClient
	}
	if a.environ == nil {
		a.environ = config.Environ()
	}
	if a.catalog == nil {
		a.catalog = tool.Catalog
	}
	return a
}

// dir is the folder of a version of a tool.
func (a *archive) dir(name string, t tool.Tool) string {
	return filepath.Join(a.tools, name, t.Version)
}

// Path is the link of a tool in tools/bin.
func (a *archive) Path(name string) string { return filepath.Join(a.tools, "bin", name) }

// State compares the link of a tool with its pin: the link must lead to the program of the pinned
// version, and that program must be there.
func (a *archive) State(name string) (tool.State, error) {
	t, ok := a.catalog[name]
	if !ok {
		return "", tool.Unknown(a.catalog, name)
	}
	link := a.Path(name)
	info, err := os.Lstat(link)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return tool.Absent, nil
	case err != nil:
		return "", fmt.Errorf("state of %s: %w", name, err)
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return tool.Outdated, nil
	}
	if _, err := os.Stat(link); err != nil {
		return tool.Broken, nil //nolint:nilerr // a link to nothing is a state, not a failure
	}
	target, err := os.Readlink(link)
	if err != nil {
		return "", fmt.Errorf("state of %s: %w", name, err)
	}
	if target != filepath.Join(a.dir(name, t), t.Binary) {
		return tool.Outdated, nil
	}
	return tool.Current, nil
}

// Installed lists the tools of the catalog whose link in tools/bin leads to a program, the
// leftovers of a link being swapped left out.
func (a *archive) Installed() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(a.tools, "bin"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("installed tools: %w", err)
	}
	var names []string
	for _, e := range entries {
		if _, ok := a.catalog[e.Name()]; !ok {
			continue
		}
		if _, err := os.Stat(a.Path(e.Name())); err == nil {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// nextSuffix names the link made aside before it replaces the one of a tool.
const nextSuffix = ".next"

// Install downloads the archive of a tool into a folder of its own under the tools, checks its
// checksum, unpacks it, renames the result into tools/<name>/<version> and swaps the link of
// tools/bin to its program.
func (a *archive) Install(ctx context.Context, name string) error {
	state, err := a.State(name)
	if err != nil {
		return err
	}
	if state == tool.Current {
		return nil
	}
	if err := a.install(ctx, name, a.catalog[name]); err != nil {
		return fmt.Errorf("install %s %s: %w", name, a.catalog[name].Version, err)
	}
	return nil
}

func (a *archive) install(ctx context.Context, name string, t tool.Tool) error {
	if err := os.MkdirAll(a.tools, 0o755); err != nil { //nolint:gosec // tools every command reads
		return err //nolint:wrapcheck // Install says which tool
	}
	a.tidy()
	tmp, err := os.MkdirTemp(a.tools, installPrefix)
	if err != nil {
		return err //nolint:wrapcheck // Install says which tool
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	archive := filepath.Join(tmp, filepath.Base(t.URL))
	if err := a.download(ctx, t, archive); err != nil {
		return err
	}
	unpacked := filepath.Join(tmp, "unpacked")
	if err := a.unpack(ctx, tmp, archive, unpacked); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(unpacked, t.Binary)); err != nil {
		return fmt.Errorf("no %s in its archive", t.Binary)
	}
	dir := a.dir(name, t)
	if err := swapIn(unpacked, dir, filepath.Join(tmp, "replaced")); err != nil {
		return err
	}
	return a.link(name, filepath.Join(dir, t.Binary))
}

// installPrefix names the folders of the downloads under the tools.
const installPrefix = ".install-"

// tidy removes the folders of the downloads older than the Tools: none is in use, since their
// caller holds the tools, and each is what an install that never finished left.
func (a *archive) tidy() {
	leftovers, _ := filepath.Glob(filepath.Join(a.tools, installPrefix+"*"))
	for _, dir := range leftovers {
		if info, err := os.Lstat(dir); err == nil && info.ModTime().Before(a.made) {
			_ = os.RemoveAll(dir)
		}
	}
}

// swapIn renames the folder unpacked to dir; a dir there already, the folder of a broken
// install, is renamed aside first, into the temporary folder that removes it.
func swapIn(unpacked, dir, aside string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil { //nolint:gosec // tools every command reads
		return err //nolint:wrapcheck // Install says which tool
	}
	if err := os.Rename(dir, aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err //nolint:wrapcheck // Install says which tool
	}
	return os.Rename(unpacked, dir) //nolint:wrapcheck // Install says which tool
}

// link points tools/bin/<name> at program: a link made aside, then renamed over the one there.
func (a *archive) link(name, program string) error {
	link := a.Path(name)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil { //nolint:gosec // tools every command reads
		return err //nolint:wrapcheck // Install says which tool
	}
	next := link + nextSuffix
	_ = os.Remove(next)
	if err := os.Symlink(program, next); err != nil {
		return err //nolint:wrapcheck // Install says which tool
	}
	if err := os.Rename(next, link); err != nil {
		_ = os.Remove(next)
		return err //nolint:wrapcheck // Install says which tool
	}
	return nil
}

// download writes the archive of t to path, never more than its pinned size, and refuses it
// unless its checksum is the pinned one.
func (a *archive) download(ctx context.Context, t tool.Tool, path string) error {
	if t.Size <= 0 {
		return fmt.Errorf("download %s: no size pinned", t.URL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.URL, nil)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", t.URL, resp.Status)
	}
	if resp.ContentLength > t.Size {
		return fmt.Errorf("%w: %s is %d bytes, not %d", tool.ErrTooLarge, t.URL, resp.ContentLength, t.Size)
	}
	f, err := os.Create(path) //nolint:gosec // a file of the folder of the install
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	h := sha256.New()
	// One byte more than the pin tells a larger download from the pinned one.
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, t.Size+1))
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("download: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if n > t.Size {
		return fmt.Errorf("%w: %s is more than %d bytes", tool.ErrTooLarge, t.URL, t.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != t.SHA256 {
		return fmt.Errorf("%w: %s gave %s, not %s", tool.ErrChecksum, t.URL, got, t.SHA256)
	}
	return nil
}

// unpack unpacks a .tar.gz with tar and a .zip with ditto, which keeps the links and the modes
// of the files of an app, run in the folder of the download with the environment of Colony, never
// in the folder of whoever runs it.
func (a *archive) unpack(ctx context.Context, dir, archive, dest string) error {
	if err := os.MkdirAll(dest, 0o755); err != nil { //nolint:gosec // tools every command reads
		return fmt.Errorf("unpack: %w", err)
	}
	var cmd *exec.Cmd
	switch {
	case strings.HasSuffix(archive, ".tar.gz"):
		cmd = exec.CommandContext(ctx, a.tar, "-xzf", archive, "-C", dest) //nolint:gosec // an archive checked against its checksum
	case strings.HasSuffix(archive, ".zip"):
		cmd = exec.CommandContext(ctx, a.ditto, "-x", "-k", archive, dest) //nolint:gosec // an archive checked against its checksum
	default:
		return fmt.Errorf("unpack %s: not a .tar.gz nor a .zip", filepath.Base(archive))
	}
	cmd.Dir = dir
	cmd.Env = a.environ
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("unpack: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ForRoot installs the tools of the catalog into the tools of the root of paths.
func ForRoot(paths machine.Paths) tool.Tools {
	return NewTools(paths.Tools(), Options{})
}
