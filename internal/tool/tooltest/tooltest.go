// Package tooltest is the contract every Tools and every Toolchains passes, with the archives and
// the server of releases the tests of the tools install from: no test downloads a real release.
package tooltest

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/tool"
)

// Archive makes a .tar.gz or a .zip, after the extension of name, of the files given (their path
// in the archive and their content, each a program), and gives its path, its checksum and its
// size.
func Archive(t *testing.T, name string, files map[string]string) (path, sum string, size int64) {
	t.Helper()
	src := t.TempDir()
	for file, content := range files {
		require.NoError(t, os.MkdirAll(filepath.Join(src, filepath.Dir(file)), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(src, file), []byte(content), 0o700)) //nolint:gosec // programs of the test
	}
	path = filepath.Join(t.TempDir(), name)
	cmd := exec.CommandContext(t.Context(), "/usr/bin/tar", "-czf", path, "-C", src, ".") //nolint:gosec // folders of the test
	if filepath.Ext(name) == ".zip" {
		cmd = exec.CommandContext(t.Context(), "/usr/bin/ditto", "-c", "-k", src, path) //nolint:gosec // folders of the test
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	content, err := os.ReadFile(path) //nolint:gosec // the archive of the test
	require.NoError(t, err)
	digest := sha256.Sum256(content)
	return path, hex.EncodeToString(digest[:]), int64(len(content))
}

// Serve serves the archives given by the path of their URL, as a server of releases would, until
// the test ends.
func Serve(t *testing.T, archives map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := archives[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, path)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Run runs the contract against the Tools open returns, installing the catalog given into the
// folder tools.
func Run(t *testing.T, open func(t *testing.T, tools string, catalog map[string]tool.Tool) tool.Tools) {
	t.Helper()

	// release serves two versions of a tool named lint, and an archive that does not hold its
	// program.
	release := func(t *testing.T) map[string]tool.Tool {
		t.Helper()
		older, olderSum, olderSize := Archive(t, "lint-1.tar.gz", map[string]string{"lint-1/lint": "#!/bin/sh\necho 1\n"})
		newer, newerSum, newerSize := Archive(t, "lint-2.zip", map[string]string{"lint": "#!/bin/sh\necho 2\n"})
		empty, emptySum, emptySize := Archive(t, "empty.tar.gz", map[string]string{"README": "nothing\n"})
		srv := Serve(t, map[string]string{"/lint-1.tar.gz": older, "/lint-2.zip": newer, "/empty.tar.gz": empty})
		return map[string]tool.Tool{
			"lint":     {Version: "2.0.0", URL: srv.URL + "/lint-2.zip", SHA256: newerSum, Size: newerSize, Binary: "lint"},
			"lint-old": {Version: "1.0.0", URL: srv.URL + "/lint-1.tar.gz", SHA256: olderSum, Size: olderSize, Binary: "lint-1/lint"},
			"empty":    {Version: "1.0.0", URL: srv.URL + "/empty.tar.gz", SHA256: emptySum, Size: emptySize, Binary: "empty"},
			"tampered": {Version: "1.0.0", URL: srv.URL + "/lint-1.tar.gz", SHA256: newerSum, Size: olderSize, Binary: "lint-1/lint"},
			"larger":   {Version: "1.0.0", URL: srv.URL + "/lint-1.tar.gz", SHA256: olderSum, Size: olderSize - 1, Binary: "lint-1/lint"},
			"missing":  {Version: "1.0.0", URL: srv.URL + "/missing.zip", SHA256: newerSum, Size: newerSize, Binary: "missing"},
		}
	}

	t.Run("installs a tool and links its program", func(t *testing.T) {
		tools := open(t, t.TempDir(), release(t))

		state, err := tools.State("lint")
		require.NoError(t, err)
		assert.Equal(t, tool.Absent, state)
		require.NoError(t, tools.Install(t.Context(), "lint"))

		state, err = tools.State("lint")
		require.NoError(t, err)
		assert.Equal(t, tool.Current, state)
		out, err := exec.CommandContext(t.Context(), tools.Path("lint")).Output() //nolint:gosec // the program just installed
		require.NoError(t, err)
		assert.Equal(t, "2\n", string(out))
		installed, err := tools.Installed()
		require.NoError(t, err)
		assert.Equal(t, []string{"lint"}, installed)
	})

	t.Run("leaves a current tool as it is", func(t *testing.T) {
		catalog := release(t)
		tools := open(t, t.TempDir(), catalog)
		require.NoError(t, tools.Install(t.Context(), "lint"))

		gone := catalog["lint"]
		gone.URL += ".gone"
		catalog["lint"] = gone
		require.NoError(t, tools.Install(t.Context(), "lint"), "nothing downloaded again")
	})

	t.Run("upgrades a tool whose pin changed", func(t *testing.T) {
		dir := t.TempDir()
		catalog := release(t)
		catalog["lint"] = catalog["lint-old"]
		require.NoError(t, open(t, dir, catalog).Install(t.Context(), "lint"))

		tools := open(t, dir, release(t))
		state, err := tools.State("lint")
		require.NoError(t, err)
		assert.Equal(t, tool.Outdated, state, "linked to another version than its pin")
		require.NoError(t, tools.Install(t.Context(), "lint"))

		state, err = tools.State("lint")
		require.NoError(t, err)
		assert.Equal(t, tool.Current, state)
		out, err := exec.CommandContext(t.Context(), tools.Path("lint")).Output() //nolint:gosec // the program just installed
		require.NoError(t, err)
		assert.Equal(t, "2\n", string(out))
	})

	t.Run("repairs a link whose program is gone", func(t *testing.T) {
		tools := open(t, t.TempDir(), release(t))
		require.NoError(t, tools.Install(t.Context(), "lint"))
		program, err := filepath.EvalSymlinks(tools.Path("lint"))
		require.NoError(t, err)
		require.NoError(t, os.Remove(program))

		state, err := tools.State("lint")
		require.NoError(t, err)
		assert.Equal(t, tool.Broken, state, "a broken link is not installed")
		installed, err := tools.Installed()
		require.NoError(t, err)
		assert.Empty(t, installed)
		require.NoError(t, tools.Install(t.Context(), "lint"))

		state, err = tools.State("lint")
		require.NoError(t, err)
		assert.Equal(t, tool.Current, state)
	})

	t.Run("refuses an archive that is not its pin", func(t *testing.T) {
		tools := open(t, t.TempDir(), release(t))

		err := tools.Install(t.Context(), "tampered")

		require.ErrorIs(t, err, tool.ErrChecksum)
		state, err := tools.State("tampered")
		require.NoError(t, err)
		assert.Equal(t, tool.Absent, state, "nothing linked")
	})

	t.Run("refuses a download larger than its pin", func(t *testing.T) {
		tools := open(t, t.TempDir(), release(t))

		err := tools.Install(t.Context(), "larger")

		require.ErrorIs(t, err, tool.ErrTooLarge)
		state, err := tools.State("larger")
		require.NoError(t, err)
		assert.Equal(t, tool.Absent, state, "nothing linked")
	})

	t.Run("fails on an archive without its program", func(t *testing.T) {
		tools := open(t, t.TempDir(), release(t))

		require.ErrorContains(t, tools.Install(t.Context(), "empty"), "no empty in its archive")
		state, err := tools.State("empty")
		require.NoError(t, err)
		assert.Equal(t, tool.Absent, state)
	})

	t.Run("fails on a release that is not there", func(t *testing.T) {
		tools := open(t, t.TempDir(), release(t))

		require.ErrorContains(t, tools.Install(t.Context(), "missing"), "404")
	})

	t.Run("refuses a tool out of its catalog", func(t *testing.T) {
		tools := open(t, t.TempDir(), release(t))

		require.ErrorIs(t, tools.Install(t.Context(), "nope"), tool.ErrUnknownTool)
		_, err := tools.State("nope")
		require.ErrorIs(t, err, tool.ErrUnknownTool)
	})

	t.Run("installs nothing before it is asked", func(t *testing.T) {
		installed, err := open(t, t.TempDir(), release(t)).Installed()

		require.NoError(t, err)
		assert.Empty(t, installed)
	})
}
