package env_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// commands are the commands of the environments, on the manager m, in the folder *wd.
func commands(m *env.Manager, wd *string) *cobra.Command {
	opener := func(context.Context, io.Writer) (*env.Manager, error) { return m, nil }
	root := &cobra.Command{Use: "colony", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(env.RepoCommand(opener), env.SyncCommand(opener), env.Command(opener, func() (string, error) { return *wd, nil }))
	return root
}

func runOn(t *testing.T, root *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs(args)
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func TestEnvCommands(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	src := origin(t)
	wd := ""
	root := commands(m, &wd)

	out, err := runOn(t, root, "repo", "add", "acme/api", src)
	require.NoError(t, err)
	assert.Equal(t, "acme/api added\n", out)
	_, err = runOn(t, root, "repo", "add", "acme/api", src)
	assert.Equal(t, cli.ExitRefused, cli.Code(err))

	out, err = runOn(t, root, "sync", "acme/api")
	require.NoError(t, err)
	assert.Equal(t, "acme/api fetched\n", out)

	out, err = runOn(t, root, "env", "ls")
	require.NoError(t, err)
	assert.Equal(t, "no environment\n", out)

	out, err = runOn(t, root, "env", "new", "--repo", "acme/api", "--name", "task_1")
	require.NoError(t, err)
	assert.Contains(t, out, "env task_1 ready in")
	assert.Contains(t, out, "(colony/task_1, from ")
	assert.Contains(t, out, "  ports  http=20000  metro=20001\n")

	wd = filepath.Join(must(pathsOf(t, m.Paths, repo).Env("task_1")), "src")
	out, err = runOn(t, root, "env", "show")
	require.NoError(t, err)
	assert.Contains(t, out, "env task_1, ready since")

	out, err = runOn(t, root, "env", "show", "task_1", "--json")
	require.NoError(t, err)
	var rec env.Record
	require.NoError(t, json.Unmarshal([]byte(out), &rec))
	assert.Equal(t, 20000, rec.Ports["http"])

	out, err = runOn(t, root, "env", "new", "--repo", "acme/api", "--name", "task_2", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"block":20010`)

	out, err = runOn(t, root, "env", "ls")
	require.NoError(t, err)
	assert.Equal(t, "task_1  ready  acme/api\ntask_2  ready  acme/api\n", out)
	out, err = runOn(t, root, "env", "ls", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"name":"task_2"`)

	writeFile(t, filepath.Join(must(pathsOf(t, m.Paths, repo).Env("task_1")), "draft.txt"), "work\n")
	_, err = runOn(t, root, "env", "rm", "task_1")
	require.ErrorIs(t, err, env.ErrUncommitted)
	assert.Equal(t, cli.ExitRefused, cli.Code(err), "kept: refused")
	out, err = runOn(t, root, "env", "rm", "task_1", "--discard")
	require.NoError(t, err)
	assert.Equal(t, "env task_1 removed\n", out)
	_, err = runOn(t, root, "env", "rm", "task_1")
	assert.Equal(t, cli.ExitRefused, cli.Code(err))
}

func TestEnvCommandsRefuse(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	wd := "/nowhere"
	root := commands(m, &wd)
	for _, args := range [][]string{
		{"repo", "add", "not-a-repo"},
		{"repo", "add", "acme/api", "--", "--upload-pack=x"},
		{"sync", "not-a-repo"},
		{"sync", "acme/unknown"},
		{"env", "new", "--repo", "bad", "--name", "x"},
		{"env", "new", "--repo", "acme/unknown", "--name", "x"},
		{"env", "show"},
		{"env", "show", "nope"},
		{"env", "rm", "nope"},
	} {
		_, err := runOn(t, root, args...)
		assert.Equal(t, cli.ExitRefused, cli.Code(err), args)
	}
	out, err := runOn(t, root, "env", "ls", "--json")
	require.NoError(t, err)
	assert.Equal(t, "[]\n", out)

	_, err = runOn(t, root, "repo", "add", "acme/api", filepath.Join(t.TempDir(), "none"))
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "git cannot fetch it: a problem of the Mac")
}

func TestEnvCommandsWhenTheRootCannotBeOpened(t *testing.T) {
	t.Parallel()
	opener := func(context.Context, io.Writer) (*env.Manager, error) { return nil, errors.New("INVALID_ROOT") }
	getwd := func() (string, error) { return "", os.ErrPermission }
	for _, args := range [][]string{
		{"repo", "add", "acme/api"},
		{"sync", "acme/api"},
		{"env", "new", "--repo", "acme/api", "--name", "x"},
		{"env", "show"},
		{"env", "ls"},
		{"env", "rm", "x"},
	} {
		root := &cobra.Command{Use: "colony", SilenceUsage: true, SilenceErrors: true}
		root.AddCommand(env.RepoCommand(opener), env.SyncCommand(opener), env.Command(opener, getwd))
		_, err := runOn(t, root, args...)
		assert.Equal(t, cli.ExitMachine, cli.Code(err), args)
	}

	wd := ""
	m := manager(t, gitcli.New())
	root := &cobra.Command{Use: "colony", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(env.Command(func(context.Context, io.Writer) (*env.Manager, error) { return m, nil }, getwd))
	_, err := runOn(t, root, "env", "show")
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "the current folder cannot be read")
	_ = wd

	require.NoError(t, os.MkdirAll(m.Paths.Registry(), 0o700))
	writeFile(t, filepath.Join(m.Paths.Registry(), "x.json"), "{")
	_, err = runOn(t, root, "env", "ls")
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "a broken registry")
}

func TestDescribeReadOnlyCheckouts(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	require.NoError(t, m.Registry.Save(env.Record{Name: "task_1", Checkouts: []env.Checkout{{Repo: "acme/api", Path: "/x", Branch: "main", Start: "abc", ReadOnly: true}}}))
	wd := ""
	out, err := runOn(t, commands(m, &wd), "env", "show", "task_1")
	require.NoError(t, err)
	assert.Contains(t, out, "(main, from abc) (read only)")
}

func TestExitOf(t *testing.T) {
	t.Parallel()
	coded := &cli.ExitError{Code: cli.ExitGaveUp, Err: errors.New("waited")}
	require.Same(t, coded, env.ExitOf(coded), "an error that has its code keeps it")
	assert.Equal(t, cli.ExitRefused, cli.Code(env.ExitOf(env.ErrUnpushed)))
	assert.Equal(t, cli.ExitRefused, cli.Code(env.ExitOf(env.ErrBranchCheckedOut)), "a branch checked out elsewhere is refused")
	assert.Equal(t, cli.ExitRefused, cli.Code(env.ExitOf(colonyfile.ErrProblems)))
	assert.Equal(t, cli.ExitMachine, cli.Code(env.ExitOf(errors.New("disk"))))
}
