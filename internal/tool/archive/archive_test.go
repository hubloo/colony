package archive_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/tool"
	"github.com/hubloo/colony/internal/tool/archive"
	"github.com/hubloo/colony/internal/tool/tooltest"
)

func TestTheContract(t *testing.T) {
	t.Parallel()
	tooltest.Run(t, func(_ *testing.T, tools string, catalog map[string]tool.Tool) tool.Tools {
		return archive.NewTools(tools, archive.Options{Environ: []string{"PATH=/usr/bin:/bin"}, Catalog: catalog})
	})
}

// lint serves one tool, lint, whose program is in a folder of its archive with a file beside it.
func lint(t *testing.T) map[string]tool.Tool {
	t.Helper()
	path, sum, size := tooltest.Archive(t, "lint.tar.gz", map[string]string{
		"lint/bin/lint": "#!/bin/sh\n",
		"lint/Frameworks/Lint.framework/Info.plist":   "plist",
		"lint/Frameworks/Lint.framework/Resources/en": "en",
	})
	srv := tooltest.Serve(t, map[string]string{"/lint.tar.gz": path})
	return map[string]tool.Tool{"lint": {Version: "1.0.0", URL: srv.URL + "/lint.tar.gz", SHA256: sum, Size: size, Binary: "lint/bin/lint"}}
}

func TestAToolIsUnpackedWholeUnderItsVersion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tools := archive.NewTools(dir, archive.Options{Catalog: lint(t), HTTP: http.DefaultClient})

	require.NoError(t, tools.Install(t.Context(), "lint"))

	assert.FileExists(t, filepath.Join(dir, "lint", "1.0.0", "lint", "Frameworks", "Lint.framework", "Info.plist"), "the files beside its program")
	target, err := os.Readlink(filepath.Join(dir, "bin", "lint"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "lint", "1.0.0", "lint", "bin", "lint"), target)
	assert.Equal(t, filepath.Join(dir, "bin", "lint"), tools.Path("lint"))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"bin", "lint"}, names, "the folder of the download is gone")
}

func TestTheDownloadIsUnderTheTools(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	catalog := lint(t)
	var during []string
	inner := http.DefaultTransport
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		during, _ = filepath.Glob(filepath.Join(dir, ".install-*"))
		return inner.RoundTrip(r)
	})}

	require.NoError(t, archive.NewTools(dir, archive.Options{Catalog: catalog, HTTP: client}).Install(t.Context(), "lint"))

	assert.Len(t, during, 1, "downloaded into a folder of its own under the tools, on their volume")
	after, err := filepath.Glob(filepath.Join(dir, ".install-*"))
	require.NoError(t, err)
	assert.Empty(t, after)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestABrokenInstallIsReplacedWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tools := archive.NewTools(dir, archive.Options{Catalog: lint(t)})
	require.NoError(t, tools.Install(t.Context(), "lint"))
	version := filepath.Join(dir, "lint", "1.0.0")
	require.NoError(t, os.Remove(filepath.Join(version, "lint", "bin", "lint")))
	require.NoError(t, os.WriteFile(filepath.Join(version, "stale"), nil, 0o600))

	require.NoError(t, tools.Install(t.Context(), "lint"))

	assert.FileExists(t, filepath.Join(version, "lint", "bin", "lint"))
	assert.NoFileExists(t, filepath.Join(version, "stale"), "the folder of the broken install was renamed aside, then removed")
}

func TestAFileThatIsNoLinkIsReplaced(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tools := archive.NewTools(dir, archive.Options{Catalog: lint(t)})
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "bin"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bin", "lint"), []byte("#!/bin/sh\n"), 0o700)) //nolint:gosec // a program of the test

	state, err := tools.State("lint")
	require.NoError(t, err)
	assert.Equal(t, tool.Outdated, state, "not a link Colony made")
	require.NoError(t, tools.Install(t.Context(), "lint"))

	state, err = tools.State("lint")
	require.NoError(t, err)
	assert.Equal(t, tool.Current, state)
}

func TestInstalledListsOnlyTheToolsOfTheCatalog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tools := archive.NewTools(dir, archive.Options{Catalog: lint(t)})
	require.NoError(t, tools.Install(t.Context(), "lint"))
	program := filepath.Join(dir, "lint", "1.0.0", "lint", "bin", "lint")
	require.NoError(t, os.Symlink(program, filepath.Join(dir, "bin", "lint.next")))
	require.NoError(t, os.Symlink(program, filepath.Join(dir, "bin", ".hidden")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), filepath.Join(dir, "bin", "gone")))
	require.NoError(t, os.Symlink(program, filepath.Join(dir, "bin", "other")))

	installed, err := tools.Installed()

	require.NoError(t, err)
	assert.Equal(t, []string{"lint"}, installed)
}

func TestWhatCannotBeRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bin"), nil, 0o600))
	tools := archive.NewTools(dir, archive.Options{Catalog: lint(t)})

	_, err := tools.Installed()
	require.Error(t, err, "tools/bin is a file")
	_, err = tools.State("lint")
	require.Error(t, err)
	require.Error(t, tools.Install(t.Context(), "lint"), "nothing can be linked")

	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	require.Error(t, archive.NewTools(filepath.Join(file, "tools"), archive.Options{Catalog: lint(t)}).Install(t.Context(), "lint"),
		"the tools cannot be made under a file")
}

func TestAnArchiveOfAnotherKindIsRefused(t *testing.T) {
	t.Parallel()
	path, sum, size := tooltest.Archive(t, "lint.tar.gz", map[string]string{"lint": "#!/bin/sh\n"})
	srv := tooltest.Serve(t, map[string]string{"/lint.7z": path})
	tools := archive.NewTools(t.TempDir(), archive.Options{Catalog: map[string]tool.Tool{
		"lint": {Version: "1.0.0", URL: srv.URL + "/lint.7z", SHA256: sum, Size: size, Binary: "lint"},
	}})

	require.ErrorContains(t, tools.Install(t.Context(), "lint"), "not a .tar.gz nor a .zip")
}

func TestAnArchiveThatDoesNotUnpackFails(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lint.tar.gz")
	require.NoError(t, os.WriteFile(path, []byte("not gzip"), 0o600))
	sum := sumOf(t, path)
	srv := tooltest.Serve(t, map[string]string{"/lint.tar.gz": path})
	tools := archive.NewTools(t.TempDir(), archive.Options{Catalog: map[string]tool.Tool{
		"lint": {Version: "1.0.0", URL: srv.URL + "/lint.tar.gz", SHA256: sum, Size: 8, Binary: "lint"},
	}})

	require.ErrorContains(t, tools.Install(t.Context(), "lint"), "unpack")
}

func TestADownloadThatFailsIsSaid(t *testing.T) {
	t.Parallel()
	tools := archive.NewTools(t.TempDir(), archive.Options{Catalog: map[string]tool.Tool{
		"lint":    {Version: "1.0.0", URL: "http://127.0.0.1:0/lint.tar.gz", SHA256: "00", Size: 1, Binary: "lint"},
		"local":   {Version: "1.0.0", URL: "::not a url", SHA256: "00", Size: 1, Binary: "lint"},
		"unsized": {Version: "1.0.0", URL: "http://127.0.0.1:0/lint.tar.gz", SHA256: "00", Binary: "lint"},
	}})

	require.ErrorContains(t, tools.Install(t.Context(), "lint"), "download")
	require.ErrorContains(t, tools.Install(t.Context(), "local"), "download")
	require.ErrorContains(t, tools.Install(t.Context(), "unsized"), "no size pinned")
}

func TestTheDefaultCatalog(t *testing.T) {
	t.Parallel()
	tools := archive.NewTools(t.TempDir(), archive.Options{})

	state, err := tools.State("mise")

	require.NoError(t, err)
	assert.Equal(t, tool.Absent, state)
}

func TestADownloadWithoutItsLengthStopsAtItsPin(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 4 {
			_, _ = w.Write(make([]byte, 1024))
			w.(http.Flusher).Flush() //nolint:forcetypeassert // the writer of httptest flushes
		}
	}))
	t.Cleanup(srv.Close)
	tools := archive.NewTools(t.TempDir(), archive.Options{Catalog: map[string]tool.Tool{
		"lint": {Version: "1.0.0", URL: srv.URL + "/lint.tar.gz", SHA256: "00", Size: 2048, Binary: "lint"},
	}})

	require.ErrorIs(t, tools.Install(t.Context(), "lint"), tool.ErrTooLarge, "never more than the pinned size")
}

func TestADownloadAnInstallLeftIsRemoved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	left := filepath.Join(dir, ".install-1")
	require.NoError(t, os.MkdirAll(filepath.Join(left, "unpacked"), 0o750))
	long := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(left, long, long))
	tools := archive.NewTools(dir, archive.Options{Catalog: lint(t)})
	running := filepath.Join(dir, ".install-2")
	require.NoError(t, os.Mkdir(running, 0o750))
	require.NoError(t, os.Chtimes(running, time.Now().Add(time.Minute), time.Now().Add(time.Minute)))

	require.NoError(t, tools.Install(t.Context(), "lint"))

	assert.NoDirExists(t, left, "older than the run: an install that never finished")
	assert.DirExists(t, running, "newer than the run: not one to remove")
}

// fakeUnpacker writes where it runs and its environment beside the folder of its archive, then
// unpacks as the program of macOS.
const fakeUnpacker = `#!/bin/sh
echo "$(pwd -P) $LINT_MARK" >> "$(dirname "$0")/calls"
exec /usr/bin/$(basename "$0") "$@"
`

func TestTarAndDittoRunInTheFolderOfTheDownload(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	for _, name := range []string{"tar", "ditto"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(fakeUnpacker), 0o700)) //nolint:gosec // a program of the test
	}
	dir := t.TempDir()
	path, sum, size := tooltest.Archive(t, "lint.zip", map[string]string{"lint": "#!/bin/sh\n"})
	srv := tooltest.Serve(t, map[string]string{"/lint.zip": path})
	catalog := lint(t)
	catalog["zipped"] = tool.Tool{Version: "1.0.0", URL: srv.URL + "/lint.zip", SHA256: sum, Size: size, Binary: "lint"}
	tools := archive.WithPrograms(archive.NewTools(dir, archive.Options{Catalog: catalog, Environ: []string{"PATH=/usr/bin:/bin", "LINT_MARK=colony"}}),
		filepath.Join(bin, "tar"), filepath.Join(bin, "ditto"))

	require.NoError(t, tools.Install(t.Context(), "lint"))
	require.NoError(t, tools.Install(t.Context(), "zipped"))

	data, err := os.ReadFile(filepath.Join(bin, "calls")) //nolint:gosec // the file of the test
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 2)
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	for _, line := range lines {
		assert.Regexp(t, "^"+regexp.QuoteMeta(filepath.Join(resolved, ".install-"))+"[0-9]+ colony$", line,
			"in the folder of its download, with the environment it is given")
	}
}

func sumOf(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path) //nolint:gosec // the file of the test
	require.NoError(t, err)
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

func TestForTheRoot(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	tools := archive.ForRoot(paths)

	state, err := tools.State("mise")

	require.NoError(t, err)
	assert.Equal(t, tool.Absent, state)
	assert.Equal(t, filepath.Join(paths.Tools(), "bin", "mise"), tools.Path("mise"))
}
