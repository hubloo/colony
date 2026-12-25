package env_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	colonyapi "github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// commands are the commands of the environments, asking a service of the manager m, in the
// folder *wd.
func commands(t *testing.T, m *env.Manager, wd *string) *cobra.Command {
	t.Helper()
	c := apitest.Serve(t, colonyapi.Params{Envs: m, Jobs: jobs.New(jobs.Options{Envs: m, Registry: m.Registry})})
	opener := func() (*client.Client, error) { return c, nil }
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
	root := commands(t, m, &wd)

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
	var shown colonyv1.Environment
	require.NoError(t, protojson.Unmarshal([]byte(out), &shown))
	assert.Equal(t, int32(20000), shown.GetPorts()["http"])

	out, err = runOn(t, root, "env", "new", "--repo", "acme/api", "--name", "task_2", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"http":20010`)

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
	root := commands(t, m, &wd)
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
	assert.JSONEq(t, `{"environments":[]}`, out)

	_, err = runOn(t, root, "repo", "add", "acme/api", filepath.Join(t.TempDir(), "none"))
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "git cannot fetch it: a problem of the Mac")
}

func TestEnvCommandsWhenTheServiceCannotBeReached(t *testing.T) {
	t.Parallel()
	opener := func() (*client.Client, error) { return nil, errors.New("INVALID_ROOT") }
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

	m := manager(t, gitcli.New())
	c := apitest.Serve(t, colonyapi.Params{Envs: m})
	root := &cobra.Command{Use: "colony", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(env.Command(func() (*client.Client, error) { return c, nil }, getwd))
	_, err := runOn(t, root, "env", "show")
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "the current folder cannot be read")

	require.NoError(t, os.MkdirAll(m.Paths.Registry(), 0o700))
	writeFile(t, filepath.Join(m.Paths.Registry(), "x.json"), "{")
	_, err = runOn(t, root, "env", "ls")
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "a broken registry")
}

func TestEnvNewLinksTheWorktree(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	wd := t.TempDir()
	root := commands(t, m, &wd)

	out, err := runOn(t, root, "env", "new", "--repo", "acme/api", "--name", "task_1", "--link", "thread")
	require.NoError(t, err)
	assert.Contains(t, out, "  link   "+filepath.Join(wd, "thread")+"\n", "relative to the current folder")
	assert.FileExists(t, filepath.Join(wd, "thread", "colony.yaml"))

	root = commands(t, m, &wd)
	_, err = runOn(t, root, "env", "new", "--repo", "acme/api", "--name", "task_2", "--link", filepath.Join(wd, "thread"))
	require.ErrorIs(t, err, env.ErrLinkTaken)
	assert.Equal(t, cli.ExitRefused, cli.Code(err))

	unread := env.Command(func() (*client.Client, error) { return nil, errors.New("not asked") }, func() (string, error) { return "", os.ErrPermission })
	_, err = runOn(t, unread, "new", "--repo", "acme/api", "--name", "task_2", "--link", "thread")
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
}

func TestEnvNewSaysWhenAnOlderServiceMadeNoLink(t *testing.T) {
	t.Parallel()
	answer := func(w http.ResponseWriter, msg proto.Message) {
		body, _ := protojson.Marshal(msg)
		_, _ = w.Write(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/version", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, &colonyv1.GetVersionResponse{Version: "v0.1.0", ApiVersions: []string{"v1"}})
	})
	mux.HandleFunc("POST /v1/environments", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, &colonyv1.CreateEnvironmentResponse{Environment: &colonyv1.Environment{Name: "task_1"}})
	})
	c := apitest.ServeHandler(t, mux)
	root := env.Command(func() (*client.Client, error) { return c, nil }, func() (string, error) { return "/", nil })

	_, err := runOn(t, root, "new", "--repo", "acme/api", "--name", "task_1", "--link", "/tmp/thread")

	require.ErrorContains(t, err, "older than this command")
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
}

func TestDescribeReadOnlyCheckouts(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	require.NoError(t, m.Registry.Save(env.Record{Name: "task_1", Checkouts: []env.Checkout{{Repo: "acme/api", Path: "/x", Branch: "main", Start: "abc", ReadOnly: true}}}))
	wd := ""
	out, err := runOn(t, commands(t, m, &wd), "env", "show", "task_1")
	require.NoError(t, err)
	assert.Contains(t, out, "(main, from abc) (read only)")
}
