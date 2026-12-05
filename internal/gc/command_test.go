package gc_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/api/apitest"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// opened is a collector on a new root holding acme/shop, its disk 100g with 50g free.
func opened(t *testing.T) *gc.Collector {
	t.Helper()
	root := machine.Paths{Root: t.TempDir()}
	m := env.NewManager(root, files.NewRegistry(root.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	c := &gc.Collector{Paths: root, Envs: m, Now: time.Now, Log: zerolog.Nop()}
	c.Disk = func() (machine.Disk, error) {
		return machine.Disk{Total: 100 << 30, Free: 50 << 30}, nil
	}
	require.NoError(t, c.Envs.AddRepo(t.Context(), shop, origin(t), ""))
	return c
}

// opener opens a client of a service keeping the root of c.
func opener(t *testing.T, c *gc.Collector) gc.Opener {
	t.Helper()
	served := apitest.Serve(t, api.Params{Cleanup: c, Envs: c.Envs})
	return func() (*client.Client, error) { return served, nil }
}

func run(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestTheCommandGC(t *testing.T) {
	t.Parallel()
	c := opened(t)
	old := time.Now().Add(-20 * 24 * time.Hour)
	logs := must(repoPaths(t, c.Paths, shop).Logs("task_gone"))
	write(t, filepath.Join(logs, "test.log"), "old", old)
	require.NoError(t, os.Chtimes(logs, old, old))

	out, err := run(t, gc.Command(opener(t, c)), "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, out, logs+"  (the logs of an environment gone 7 days ago)\n")
	assert.Contains(t, out, "1 to remove, ")
	assert.DirExists(t, logs, "a dry run removes nothing")

	out, err = run(t, gc.Command(opener(t, c)), "--dry-run", "--json")
	require.NoError(t, err)
	var listed colonyv1.CollectGarbageResponse
	require.NoError(t, protojson.Unmarshal([]byte(out), &listed))
	assert.True(t, listed.GetDryRun())
	require.Len(t, listed.GetRemovals(), 1)
	assert.Equal(t, logs, listed.GetRemovals()[0].GetPath())
	assert.Equal(t, int64(3), listed.GetBytes())

	out, err = run(t, gc.Command(opener(t, c)))
	require.NoError(t, err)
	assert.Contains(t, out, "1 removed, freed ")
	assert.NoDirExists(t, logs)

	out, err = run(t, gc.Command(opener(t, c)), "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"dry_run":false,"removals":[],"bytes":"0","freed_bytes":"0"}`, out, "nothing left to remove")
}

func TestTheCommandGCSparesTheEnvironmentsTheServiceRuns(t *testing.T) {
	t.Parallel()
	c := opened(t)
	rec, err := c.Envs.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	c.Disk = func() (machine.Disk, error) { return machine.Disk{Total: 100, Free: 5}, nil }
	busy := true
	c.Busy = func(string) bool { return busy }
	write(t, filepath.Join(rec.Checkouts[0].Path, "build", "app.bin"), "built", time.Now())
	served := opener(t, c)

	out, err := run(t, gc.Command(served), "--dry-run")
	require.NoError(t, err)
	assert.NotContains(t, out, "build", "the service knows it runs")

	busy = false
	out, err = run(t, gc.Command(served), "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, out, filepath.Join(rec.Checkouts[0].Path, "build"))
}

func TestTheCommandGCReportsWhatFailed(t *testing.T) {
	t.Parallel()
	c := opened(t)
	require.NoError(t, os.MkdirAll(c.Paths.Registry(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(c.Paths.Registry(), "broken.json"), []byte("{"), 0o600))
	_, err := run(t, gc.Command(opener(t, c)))
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
	_, err = run(t, gc.Command(opener(t, c)), "--dry-run")
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
}

func TestTheCommandGCWhenThePassFailsPartly(t *testing.T) {
	t.Parallel()
	c := opened(t)
	require.NoError(t, os.RemoveAll(repoPaths(t, c.Paths, shop).Git()))
	require.NoError(t, os.MkdirAll(repoPaths(t, c.Paths, shop).Git(), 0o750))
	_, err := run(t, gc.Command(opener(t, c)))
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
}

func TestTheCommandDu(t *testing.T) {
	t.Parallel()
	c := opened(t)
	write(t, filepath.Join(c.Paths.Tools(), "bin", "tool"), "12345", time.Now())

	out, err := run(t, gc.DuCommand(opener(t, c)))
	require.NoError(t, err)
	for _, name := range []string{
		"tools", "cache", "cache-trusted", "colony",
		"acme/shop git", "acme/shop envs", "acme/shop cache", "acme/shop cache-trusted", "acme/shop logs",
		"acme/shop artifacts", "acme/shop homes", "acme/shop builds",
	} {
		assert.Contains(t, out, "  "+name+"\n", name)
	}
	assert.Contains(t, out, "free 50g of 100g\n")

	out, err = run(t, gc.DuCommand(opener(t, c)), "--json")
	require.NoError(t, err)
	var usage colonyv1.GetDiskUsageResponse
	require.NoError(t, protojson.Unmarshal([]byte(out), &usage))
	assert.Equal(t, int64(50<<30), usage.GetFreeBytes())
	assert.Equal(t, int64(100<<30), usage.GetTotalBytes())
	require.Len(t, usage.GetParts(), 12)
	for _, p := range usage.GetParts() {
		if p.GetName() == "tools" {
			assert.Equal(t, int64(5), p.GetBytes())
		}
	}

	c.Disk = func() (machine.Disk, error) { return machine.Disk{}, errors.New("statfs failed") }
	out, err = run(t, gc.DuCommand(opener(t, c)))
	require.NoError(t, err)
	assert.NotContains(t, out, "free ", "a disk that cannot be measured says nothing of its space")
}

func TestTheCommandDuOfABrokenRoot(t *testing.T) {
	t.Parallel()
	c := opened(t)
	c.Envs.Paths.Root = filepath.Join(c.Paths.Root, "[")
	c.Paths.Root = c.Envs.Paths.Root
	_, err := run(t, gc.DuCommand(opener(t, c)))
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "the repositories cannot be listed")
}

func TestTheCommandsWhenTheServiceCannotBeReached(t *testing.T) {
	t.Parallel()
	failing := func() (*client.Client, error) { return nil, errors.New("no root") }
	for _, cmd := range []*cobra.Command{gc.Command(failing), gc.DuCommand(failing)} {
		_, err := run(t, cmd)
		assert.Equal(t, cli.ExitMachine, cli.Code(err), cmd.Name())
		require.ErrorContains(t, err, "no root")
	}
}

func TestDiskOfMeasuresTheVolumeOfTheRoot(t *testing.T) {
	t.Parallel()
	disk, err := gc.DiskOf(machine.Paths{Root: filepath.Join(t.TempDir(), "not", "made")})()
	require.NoError(t, err)
	assert.Positive(t, disk.Total)
	assert.LessOrEqual(t, disk.Free, disk.Total)
	assert.IsType(t, colonyfile.Memory(0), disk.Free)
}

func TestTheCommandGCSaysWhichEnvironmentsGo(t *testing.T) {
	t.Parallel()
	c := opened(t)
	rec, err := c.Envs.New(t.Context(), env.Request{Name: "task_gone", Repo: shop})
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(rec.Checkouts[0].Path))
	served := opener(t, c)

	out, err := run(t, gc.Command(served), "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, out, rec.Checkouts[0].Path+"  (the environment task_gone, its worktree gone)\n")
	_, err = c.Envs.Registry.Load("task_gone")
	require.NoError(t, err, "a dry run removes nothing")

	out, err = run(t, gc.Command(served))
	require.NoError(t, err)
	assert.Contains(t, out, "(the environment task_gone, its worktree gone)\n")
	_, err = c.Envs.Registry.Load("task_gone")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}
