package run_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/tool/mise"
	"github.com/hubloo/colony/internal/toolchain/userpath"
)

// fakeBun writes a bun into dir that tells version.
func fakeBun(t *testing.T, dir, version string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bun"), []byte("#!/bin/sh\necho "+version+"\n"), 0o700)) //nolint:gosec // the fake toolchain
}

func TestACommandRunsOnTheVersionTheRootHoldsWhenTheUsersIsAnother(t *testing.T) {
	t.Parallel()
	f, _ := cachedFixture(t, map[string]colonyfile.Command{"test": {Run: "bun --version", CPU: 1, Memory: gb}})
	user := filepath.Join(t.TempDir(), "bin")
	fakeBun(t, user, "1.3.11")
	rootBin := filepath.Join(f.paths.Tools(), "mise", "installs", "bun", "1.4.5", "bin")
	fakeBun(t, rootBin, "1.4.5")
	f.runner.Environ = userEnv{"PATH=" + user + ":/usr/bin:/bin", "LC_ALL=C"}
	f.runner.Toolchains = userpath.NewWithOptions(userpath.Options{Root: mise.RootOf(f.paths)})
	f.file.Toolchain = map[string]string{"bun": "1.4.5"}

	res, out := f.ask(t, f.job("test"))
	assert.False(t, res.Cached)
	assert.Equal(t, "1.4.5\n", out, "the root's bun first on the PATH, before the user's")
	res, out = f.ask(t, f.job("test"))
	assert.True(t, res.Cached, "replayed: the same files, on the same version")
	assert.Contains(t, out, "1.4.5\n")

	p, err := f.runner.Prepare(context.Background(), f.env, f.file, "test", colonyfile.Command{Run: "bun --version", CPU: 1})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"bun": "1.4.5"}, p.Toolchains, "the key holds the version the command runs")
	var path string
	for _, kv := range p.Environ {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v
		}
	}
	assert.True(t, strings.HasPrefix(path, rootBin+":"), path)
}
