package api_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const colonyFile = `version: 1
ports: [http]
commands:
  test: { run: "echo testing $COLONY_ENV $*", cpu: 1, memory: 1g }
  lint: { run: "sleep 30", cpu: 1, memory: 1g }
  check: [test]
`

// raw sends a request with body to the service of c, its socket reached by hand.
func raw(t *testing.T, c *client.Client, method, path, contentType string, body []byte) *http.Response {
	t.Helper()
	httpClient := unixClient(c.Paths().Socket())
	req, err := http.NewRequestWithContext(t.Context(), method, "http://colony"+path, bytes.NewReader(body))
	require.NoError(t, err)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := httpClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func apiError(t *testing.T, err error) *client.APIError {
	t.Helper()
	apiErr, ok := errors.AsType[*client.APIError](err)
	require.True(t, ok, "%v", err)
	return apiErr
}

func TestARunStreamsItsOutputThenItsEnd(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()

	resp := raw(t, s.Client, http.MethodPost, "/v1/runs", "", []byte(`{"folder":"`+dir+`","command":"test","args":["a b"],"unknown":1}`))

	assert.Equal(t, api.ContentTypeStream, resp.Header.Get("Content-Type"))
	var lines []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	require.Len(t, lines, 3)
	var accepted colonyv1.RunCommandResponse
	require.NoError(t, protojson.Unmarshal([]byte(lines[0]), &accepted))
	runID := accepted.GetAccepted().GetRunId()
	assert.True(t, strings.HasPrefix(runID, "run-"), "the first line names the run")
	assert.Equal(t, "task_1", accepted.GetAccepted().GetEnvironment())
	assert.JSONEq(t, `{"output":{"text":"testing task_1 a b\n"}}`, lines[1])
	var end colonyv1.RunCommandResponse
	require.NoError(t, protojson.Unmarshal([]byte(lines[2]), &end))
	require.NotNil(t, end.GetEnd())
	assert.Zero(t, end.GetEnd().GetExitCode())
	assert.Equal(t, runID, end.GetEnd().GetRunId())
	require.Len(t, end.GetEnd().GetResults(), 1)
	result := end.GetEnd().GetResults()[0]
	assert.Equal(t, "test", result.GetName())
	assert.True(t, result.GetStarted())
	assert.Equal(t, filepath.Join(s.Paths.Root, "repos", "acme", "api", "logs", "task_1", "test.log"), result.GetLog())

	var out strings.Builder
	var told *colonyv1.RunAccepted
	answer, err := s.Client.Run(t.Context(), client.RunOptions{
		Folder: dir, Command: "test", Args: []string{"a b"}, Accepted: func(a *colonyv1.RunAccepted) { told = a },
	}, &out)
	require.NoError(t, err)
	assert.Equal(t, told.GetRunId(), answer.End.GetRunId())
	assert.NotEqual(t, runID, told.GetRunId(), "each run its own")
	assert.True(t, answer.End.GetResults()[0].GetCached(), "the same files passed")
	assert.NotNil(t, answer.End.GetResults()[0].GetCachedAt())
	assert.Contains(t, out.String(), "testing task_1 a b\n")
}

func TestARunRefusedEndsAtOnceWithItsError(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})

	answer, err := s.Client.Run(t.Context(), client.RunOptions{Folder: t.TempDir(), Command: "test"}, &strings.Builder{})

	require.NoError(t, err)
	assert.Equal(t, "ENV_NOT_FOUND", answer.End.GetError().GetCode())
	assert.Equal(t, int32(cli.ExitRefused), answer.End.GetExitCode())

	answer, err = s.Client.Wait(t.Context(), client.WaitOptions{Folder: t.TempDir(), Command: "test"}, &strings.Builder{})
	require.NoError(t, err)
	assert.Equal(t, "ENV_NOT_FOUND", answer.End.GetError().GetCode())
}

func TestARunThatGoesOnEndsWithWhereItIs(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()
	hold, err := s.Queue.Acquire(t.Context(), queue.Run{Env: "other", Name: "build", CPU: 4, Memory: 1 << 30})
	require.NoError(t, err)

	answer, err := s.Client.Run(t.Context(), client.RunOptions{Folder: dir, Command: "lint", Wait: 100 * time.Millisecond}, &strings.Builder{})
	require.NoError(t, err)
	require.NotNil(t, answer.Pending)
	if answer.Pending.GetPosition() == 1 {
		assert.Equal(t, "waiting for a place: lint is 1st in the queue of the Mac, it keeps its place", answer.Pending.GetState())
	}

	runID := answer.Pending.GetRunId()
	assert.NotEmpty(t, runID)
	// Its environment set up first, which a busy Mac takes longer than the wait of the request for.
	require.Eventually(t, func() bool { return len(s.Queue.Snapshot().Waiting) == 1 }, time.Minute, 10*time.Millisecond)
	from := int64(0)
	answer, err = s.Client.Wait(t.Context(), client.WaitOptions{Folder: dir, Command: "lint", Wait: 100 * time.Millisecond, From: &from}, nil)
	require.NoError(t, err, "a nil writer writes nowhere")
	assert.Equal(t, int32(1), answer.Pending.GetPosition())
	assert.Equal(t, runID, answer.Pending.GetRunId(), "the same run")
	assert.Zero(t, answer.Pending.GetOffset(), "nothing printed yet")
	hold.Release()

	q, err := s.Client.Queue(t.Context())
	require.NoError(t, err)
	assert.InDelta(t, 4.0, q.GetBudget().GetCpu(), 0)
}

func TestTheEnvironmentsThroughTheAPI(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	ctx := t.Context()
	events, err := s.Client.Events(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = events.Close() })

	made, err := s.Client.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	assert.Equal(t, "task_1", made.GetName())
	assert.Equal(t, "acme/api", made.GetRepository())
	assert.Equal(t, env.StateReady, made.GetState())
	assert.Equal(t, colonyv1.EnvironmentState_ENVIRONMENT_STATE_READY, made.GetStatus())
	assert.Equal(t, int32(20000), made.GetPorts()["http"])
	require.Len(t, made.GetCheckouts(), 1)
	assert.Equal(t, "colony/task_1", made.GetCheckouts()[0].GetBranch())
	ev, err := events.Next()
	require.NoError(t, err)
	assert.Equal(t, "task_1", ev.GetEnvironmentCreated().GetEnvironment().GetName())

	_, err = s.Client.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	assert.Equal(t, http.StatusConflict, apiError(t, err).Status)
	require.ErrorIs(t, err, env.ErrEnvExists)
	_, err = s.Client.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme", Name: "x"})
	assert.Equal(t, http.StatusBadRequest, apiError(t, err).Status)
	_, err = s.Client.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "Bad Name"})
	require.ErrorIs(t, err, env.ErrInvalidName)

	all, err := s.Client.Environments(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	got, err := s.Client.Environment(ctx, "task_1")
	require.NoError(t, err)
	assert.Equal(t, made.GetCheckouts()[0].GetPath(), got.GetCheckouts()[0].GetPath())
	found, err := s.Client.FindEnvironment(ctx, filepath.Join(got.GetCheckouts()[0].GetPath(), "src"))
	require.NoError(t, err)
	assert.Equal(t, "task_1", found.GetName())
	_, err = s.Client.Environment(ctx, "nope")
	assert.Equal(t, http.StatusNotFound, apiError(t, err).Status)
	_, err = s.Client.FindEnvironment(ctx, t.TempDir())
	require.ErrorIs(t, err, env.ErrEnvNotFound)

	require.NoError(t, os.WriteFile(filepath.Join(got.GetCheckouts()[0].GetPath(), "draft.txt"), []byte("work\n"), 0o600))
	err = s.Client.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1", Discard: false})
	require.ErrorIs(t, err, env.ErrUncommitted)
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	resp := raw(t, s.Client, http.MethodDelete, "/v1/environments/task_1?discard=maybe", "", nil)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.NoError(t, s.Client.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1", Discard: true}))
	for {
		ev, err = events.Next()
		require.NoError(t, err)
		if removed := ev.GetEnvironmentRemoved(); removed != nil {
			assert.Equal(t, "task_1", removed.GetEnvironment().GetName())
			break
		}
	}
	all, err = s.Client.Environments(ctx)
	require.NoError(t, err)
	assert.Empty(t, all)
}

func TestTheRepositoriesThroughTheAPI(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	ctx := t.Context()

	require.NoError(t, s.Client.SyncRepository(ctx, &colonyv1.SyncRepositoryRequest{Repository: "acme/api"}))
	err := s.Client.SyncRepository(ctx, &colonyv1.SyncRepositoryRequest{Repository: "acme/unknown"})
	require.ErrorIs(t, err, env.ErrUnknownRepo)
	assert.Equal(t, http.StatusNotFound, apiError(t, err).Status)
	err = s.Client.SyncRepository(ctx, &colonyv1.SyncRepositoryRequest{Repository: "not-a-repo"})
	require.ErrorIs(t, err, env.ErrInvalidRepo)

	require.NoError(t, s.Client.AddRepository(ctx, &colonyv1.AddRepositoryRequest{Repository: "acme/web", Url: s.Origin}))
	require.Eventually(t, func() bool {
		active, err := s.Envs.ActiveBase(env.Repo{Owner: "acme", Name: "web"})
		return err == nil && active != ""
	}, 30*time.Second, 10*time.Millisecond, "base/ is made once the repository is added")
	err = s.Client.AddRepository(ctx, &colonyv1.AddRepositoryRequest{Repository: "acme/web", Url: s.Origin})
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	err = s.Client.AddRepository(ctx, &colonyv1.AddRepositoryRequest{Repository: "acme/gone", Url: filepath.Join(t.TempDir(), "none")})
	assert.Equal(t, cli.ExitMachine, client.ExitCode(err), "git cannot fetch it: a problem of the Mac")
	err = s.Client.AddRepository(ctx, &colonyv1.AddRepositoryRequest{Repository: "nope"})
	require.ErrorIs(t, err, env.ErrInvalidRepo)
}

func TestTheCleanupThroughTheAPI(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	ctx := t.Context()
	logs := filepath.Join(s.Paths.Root, "repos", "acme", "api", "logs", "task_gone")
	require.NoError(t, os.MkdirAll(logs, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(logs, "test.log"), []byte("old"), 0o600))
	old := time.Now().Add(-20 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(logs, "test.log"), old, old))
	require.NoError(t, os.Chtimes(logs, old, old))

	listed, err := s.Client.CollectGarbage(ctx, &colonyv1.CollectGarbageRequest{DryRun: true})
	require.NoError(t, err)
	assert.True(t, listed.GetDryRun())
	require.Len(t, listed.GetRemovals(), 1)
	assert.Equal(t, int64(3), listed.GetBytes())
	assert.DirExists(t, logs)

	done, err := s.Client.CollectGarbage(ctx, &colonyv1.CollectGarbageRequest{DryRun: false})
	require.NoError(t, err)
	require.Len(t, done.GetRemovals(), 1)
	assert.NoDirExists(t, logs)

	usage, err := s.Client.DiskUsage(ctx)
	require.NoError(t, err)
	assert.Positive(t, usage.GetTotalBytes())
	assert.NotEmpty(t, usage.GetParts())

	s.Cleanup.Paths.Root = filepath.Join(s.Paths.Root, "[")
	s.Envs.Paths.Root = s.Cleanup.Paths.Root
	_, err = s.Client.DiskUsage(ctx)
	assert.Equal(t, cli.ExitMachine, client.ExitCode(err))
	_, err = s.Client.CollectGarbage(ctx, &colonyv1.CollectGarbageRequest{DryRun: true})
	assert.Equal(t, cli.ExitMachine, client.ExitCode(err))
}

func TestABodyThatDoesNotReadIsRefused(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	for _, path := range []string{"/v1/runs", "/v1/runs/wait", "/v1/environments", "/v1/environments:find", "/v1/repositories", "/v1/repositories:sync", "/v1/gc"} {
		resp := raw(t, s.Client, http.MethodPost, path, "", []byte("{not json"))
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, path)
		var got colonyv1.Error
		read(t, resp, &got)
		assert.Equal(t, "INVALID_ARGUMENT", got.GetCode(), path)
	}
}

func TestARequestInProtobufIsRead(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	body, err := proto.Marshal(&colonyv1.SyncRepositoryRequest{Repository: "acme/api"})
	require.NoError(t, err)

	resp := raw(t, s.Client, http.MethodPost, "/v1/repositories:sync", api.ContentTypeProtobuf, body)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestAMethodARouteDoesNotAnswerIsRefused(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})

	resp := raw(t, s.Client, http.MethodPut, "/v1/environments", "", nil)

	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.Equal(t, "GET, POST", resp.Header.Get("Allow"))
	var got colonyv1.Error
	read(t, resp, &got)
	assert.Equal(t, "/v1/environments answers GET and POST only", got.GetMessage())
}

func TestTheCodesOfTheErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err    error
		exit   int
		status int
		code   string
	}{
		{fmt.Errorf("%w: task_1", env.ErrEnvNotFound), cli.ExitRefused, http.StatusNotFound, "ENV_NOT_FOUND"},
		{fmt.Errorf("%w: task_1", env.ErrUnpushed), cli.ExitRefused, http.StatusConflict, "UNPUSHED_WORK"},
		{fmt.Errorf("%w: deploy", run.ErrUnknownCommand), cli.ExitRefused, http.StatusBadRequest, "UNKNOWN_COMMAND"},
		{fmt.Errorf("%w: go 1.30", toolchain.ErrMissingToolchain), cli.ExitRefused, http.StatusBadRequest, "MISSING_TOOLCHAIN"},
		{fmt.Errorf("%w: x", colonyfile.ErrProblems), cli.ExitRefused, http.StatusBadRequest, "COLONY_FILE_PROBLEMS"},
		{fmt.Errorf("wait: %w", queue.ErrWaitedTooLong), cli.ExitGaveUp, http.StatusGatewayTimeout, "WAITED_TOO_LONG"},
		{fmt.Errorf("%w after 1s", run.ErrTimedOut), cli.ExitFailed, http.StatusUnprocessableEntity, "COMMAND_TIMED_OUT"},
		{context.DeadlineExceeded, cli.ExitGaveUp, http.StatusGatewayTimeout, api.MacProblem},
		{fmt.Errorf("%w: 9%% free", gc.ErrVolumeFull), cli.ExitMachine, http.StatusInsufficientStorage, "VOLUME_FULL"},
		{fmt.Errorf("%w: api", proc.ErrUnknownProcess), cli.ExitRefused, http.StatusNotFound, "UNKNOWN_PROCESS"},
		{fmt.Errorf("%w: api", proc.ErrCrashed), cli.ExitFailed, http.StatusUnprocessableEntity, "PROCESS_CRASHED"},
		{fmt.Errorf("stopped: %w: task_1 goes", jobs.ErrStopped), cli.ExitFailed, http.StatusUnprocessableEntity, "RUN_STOPPED"},
		{errors.Join(errors.New("git failed"), fmt.Errorf("x: %w", jobs.ErrNothingRunning)), cli.ExitRefused, http.StatusNotFound, "NOTHING_RUNNING"},
		{errors.New("disk: no space"), cli.ExitMachine, http.StatusInternalServerError, api.MacProblem},
	} {
		assert.Equal(t, c.exit, api.ExitCode(c.err), c.err)
		assert.Equal(t, c.status, api.Status(c.err), c.err)
		assert.Equal(t, c.code, api.ErrorCode(c.err), c.err)
	}
	assert.Equal(t, 0, api.ExitCode(nil))
}

// unixClient is an HTTP client of the socket at path.
func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

// databases answers colony db as a database would: the rows of a statement, a seed that fails.
type databases struct{ database.Database }

func (databases) Do(_ context.Context, e database.Environment, _ *colonyfile.File, action, arg string, out io.Writer) (string, error) {
	_, _ = io.WriteString(out, "migrated "+e.Name+"\n")
	if action == database.ActionSQL {
		return "rows of " + arg + "\n", nil
	}
	return "", fmt.Errorf("%w: default", database.ErrSeed)
}

const databaseFile = `version: 1
services:
  db: { type: postgres, image: postgres:18.1-alpine, memory: 1g }
database:
  service: db
  migrate: { sql: [db/*.sql] }
  seed:
    default: { sql: [] }
commands:
  test: { run: "echo testing", cpu: 1, memory: 1g }
  check: [test]
`

func TestTheDatabaseOfAnEnvironmentThroughTheAPI(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": databaseFile})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()
	j := jobs.New(jobs.Options{Envs: s.Envs, Registry: s.Envs.Registry, Runner: s.Runner, Paths: s.Paths, Databases: databases{}})
	c := apitest.Serve(t, api.Params{Jobs: j})

	out, err := c.Database(t.Context(), &colonyv1.AskDatabaseRequest{Folder: dir, Action: database.ActionSQL, Arg: "select 1"})
	require.NoError(t, err)
	assert.Equal(t, "rows of select 1\n", out.GetResult())
	assert.Equal(t, "migrated task_1\n", out.GetOutput())

	_, err = c.Database(t.Context(), &colonyv1.AskDatabaseRequest{Folder: dir, Action: database.ActionReset, Arg: ""})
	require.ErrorIs(t, err, database.ErrSeed)
	assert.Equal(t, cli.ExitFailed, client.ExitCode(err), "what failed says so")
	assert.Equal(t, http.StatusUnprocessableEntity, apiError(t, err).Status)

	_, err = s.Client.Database(t.Context(), &colonyv1.AskDatabaseRequest{Folder: dir, Action: database.ActionSQL, Arg: "select 1"})
	require.ErrorIs(t, err, database.ErrNoDatabase, "a service that runs no databases")
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	_, err = c.Database(t.Context(), &colonyv1.AskDatabaseRequest{Folder: t.TempDir(), Action: database.ActionSQL, Arg: "select 1"})
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestAnEnvironmentStartsFromAnotherThroughTheAPI(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	_, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)

	made, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_2", From: "task_1"})
	require.NoError(t, err)
	assert.Equal(t, "colony/task_2", made.GetCheckouts()[0].GetBranch())

	_, err = s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_3", From: "task_1", Base: "origin/main"})
	require.ErrorIs(t, err, env.ErrInvalidSource)
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
}

func TestAnEnvironmentIsLinkedThroughTheAPI(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": colonyFile})
	path := filepath.Join(t.TempDir(), "thread")

	made, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1", Link: path})
	require.NoError(t, err)
	assert.Equal(t, path, made.GetLink())
	assert.FileExists(t, filepath.Join(path, "colony.yaml"))

	_, err = s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_2", Link: path})
	require.ErrorIs(t, err, env.ErrLinkTaken, "the link of task_1")
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	assert.Equal(t, http.StatusConflict, apiError(t, err).Status)
	_, err = s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_2", Link: "thread"})
	require.ErrorIs(t, err, env.ErrInvalidLink)
	assert.Equal(t, http.StatusBadRequest, apiError(t, err).Status)
}
