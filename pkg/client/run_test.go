package client_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// service answers the version of this client, then route answers the other requests; asked keeps
// what each was sent.
type service struct {
	asked map[string]string
}

func serve(t *testing.T, route http.HandlerFunc) (*client.Client, *service) {
	t.Helper()
	s := &service{asked: map[string]string{}}
	root := shortRoot(t)
	mux := http.NewServeMux()
	mux.Handle("/v1/version", versionOf(client.APIVersion))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.asked[r.Method+" "+r.URL.RequestURI()] = string(body)
		route(w, r)
	})
	fake(t, root, mux)
	return newClient(t, root), s
}

func TestRunGivesTheOutputThenTheEnd(t *testing.T) {
	c, s := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_Output{Output: &colonyv1.RunOutput{Text: "ok\n"}}})
		_, _ = w.Write([]byte(`{"from_a_newer_service":{}}` + "\n"))
		write(w, &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_End{End: &colonyv1.RunEnd{
			Results: []*colonyv1.CommandResult{{Name: "test", Started: true}},
		}}})
	})
	var out strings.Builder

	answer, err := c.Run(t.Context(), client.RunOptions{
		Folder: "/w", Command: "test", Args: []string{"-v"}, NoCache: true, Passed: map[string]string{"TOKEN": "t"}, Wait: 3e9,
	}, &out)

	require.NoError(t, err)
	assert.Equal(t, "ok\n", out.String())
	require.NotNil(t, answer.End)
	assert.Equal(t, "test", answer.End.GetResults()[0].GetName())
	var sent colonyv1.RunCommandRequest
	require.NoError(t, protojson.Unmarshal([]byte(s.asked["POST /v1/runs"]), &sent))
	assert.Equal(t, "/w", sent.GetFolder())
	assert.Equal(t, []string{"-v"}, sent.GetArgs())
	assert.True(t, sent.GetNoCache())
	assert.Equal(t, "t", sent.GetPassed()["TOKEN"])
	assert.InDelta(t, 3.0, sent.GetWait().AsDuration().Seconds(), 0)
}

func TestWaitGivesWhereACommandThatGoesOnIs(t *testing.T) {
	c, s := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.WaitRunResponse{Frame: &colonyv1.WaitRunResponse_Pending{Pending: &colonyv1.RunPending{State: "running", Position: 0}}})
	})

	answer, err := c.Wait(t.Context(), client.WaitOptions{Folder: "/w", Command: "test", Wait: 1e9}, io.Discard)

	require.NoError(t, err)
	assert.Equal(t, "running", answer.Pending.GetState())
	assert.Contains(t, s.asked["POST /v1/runs/wait"], `"command":"test"`)
}

func TestARunWhoseAnswerEndsEarlyIsLost(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_Output{Output: &colonyv1.RunOutput{Text: "half"}}})
	})

	_, err := c.Run(t.Context(), client.RunOptions{Folder: "/w", Command: "test"}, io.Discard)

	require.ErrorIs(t, err, client.ErrServiceLost)
	assert.Equal(t, cli.ExitMachine, client.ExitCode(err))
}

func TestARunWhoseLineDoesNotReadIsLost(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{broken\n")) })

	_, err := c.Run(t.Context(), client.RunOptions{Folder: "/w", Command: "test"}, io.Discard)

	require.ErrorIs(t, err, client.ErrServiceLost)
}

func TestARunWhoseOutputCannotBeWrittenFails(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_Output{Output: &colonyv1.RunOutput{Text: "x"}}})
	})

	_, err := c.Run(t.Context(), client.RunOptions{Folder: "/w", Command: "test"}, failingWriter{})

	require.ErrorContains(t, err, "write the output of the command")
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestARunTheServiceRefusesGivesItsError(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		write(w, &colonyv1.Error{Code: "INVALID_ARGUMENT", Message: "read the request: x"})
	})

	_, err := c.Run(t.Context(), client.RunOptions{Folder: "/w", Command: "test"}, io.Discard)

	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
}

func TestTheEnvironmentsOfTheService(t *testing.T) {
	environment := &colonyv1.Environment{Name: "task_1", Repository: "acme/api"}
	c, s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/environments":
			write(w, &colonyv1.ListEnvironmentsResponse{Environments: []*colonyv1.Environment{environment}})
		case "POST /v1/environments":
			write(w, &colonyv1.CreateEnvironmentResponse{Environment: environment})
		case "GET /v1/environments/task_1":
			write(w, &colonyv1.GetEnvironmentResponse{Environment: environment})
		case "POST /v1/environments:find":
			write(w, &colonyv1.FindEnvironmentResponse{Environment: environment})
		case "DELETE /v1/environments/task_1", "POST /v1/repositories", "POST /v1/repositories:sync":
			write(w, &colonyv1.RemoveEnvironmentResponse{})
		case "POST /v1/gc":
			write(w, &colonyv1.CollectGarbageResponse{DryRun: true, Bytes: 3})
		case "GET /v1/du":
			write(w, &colonyv1.GetDiskUsageResponse{FreeBytes: 1})
		case "GET /v1/queue":
			write(w, &colonyv1.GetQueueResponse{Queue: &colonyv1.QueueSnapshot{Budget: &colonyv1.Resources{Cpu: 8}}})
		default:
			w.WriteHeader(http.StatusNotFound)
			write(w, &colonyv1.Error{Code: "NOT_FOUND", Message: "no route"})
		}
	})
	ctx := t.Context()

	all, err := c.Environments(ctx)
	require.NoError(t, err)
	assert.Len(t, all, 1)
	made, err := c.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	assert.Equal(t, "task_1", made.GetName())
	got, err := c.Environment(ctx, "task_1")
	require.NoError(t, err)
	assert.Equal(t, "acme/api", got.GetRepository())
	found, err := c.FindEnvironment(ctx, "/w")
	require.NoError(t, err)
	assert.Equal(t, "task_1", found.GetName())
	require.NoError(t, c.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1", Discard: true}))
	assert.Contains(t, s.asked, "DELETE /v1/environments/task_1?discard=true")
	require.NoError(t, c.AddRepository(ctx, &colonyv1.AddRepositoryRequest{Repository: "acme/api"}))
	require.NoError(t, c.SyncRepository(ctx, &colonyv1.SyncRepositoryRequest{Repository: "acme/api"}))
	removed, err := c.CollectGarbage(ctx, &colonyv1.CollectGarbageRequest{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, int64(3), removed.GetBytes())
	usage, err := c.DiskUsage(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), usage.GetFreeBytes())
	q, err := c.Queue(ctx)
	require.NoError(t, err)
	assert.InDelta(t, 8.0, q.GetBudget().GetCpu(), 0)

	_, err = c.Environment(ctx, "nope")
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
}

func TestTheCallsOfAServiceGoneFail(t *testing.T) {
	c := newClient(t, shortRoot(t))
	ctx := t.Context()
	for _, call := range []func() error{
		func() error { _, err := c.Environments(ctx); return err },
		func() error { _, err := c.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{}); return err },
		func() error { _, err := c.Environment(ctx, "task_1"); return err },
		func() error { _, err := c.FindEnvironment(ctx, "/w"); return err },
		func() error {
			return c.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1", Discard: false})
		},
		func() error { return c.AddRepository(ctx, &colonyv1.AddRepositoryRequest{}) },
		func() error { return c.SyncRepository(ctx, &colonyv1.SyncRepositoryRequest{Repository: "acme/api"}) },
		func() error {
			_, err := c.CollectGarbage(ctx, &colonyv1.CollectGarbageRequest{DryRun: false})
			return err
		},
		func() error { _, err := c.DiskUsage(ctx); return err },
		func() error { _, err := c.Queue(ctx); return err },
		func() error { _, err := c.Run(ctx, client.RunOptions{}, io.Discard); return err },
		func() error { _, err := c.Wait(ctx, client.WaitOptions{}, io.Discard); return err },
	} {
		err := call()
		require.ErrorIs(t, err, client.ErrNotRunning)
		assert.Equal(t, cli.ExitMachine, client.ExitCode(err))
	}
}

func TestTheExitCodeOfAnError(t *testing.T) {
	assert.Equal(t, 0, client.ExitCode(nil))
	assert.Equal(t, cli.ExitRefused, client.ExitCode(&client.APIError{Status: http.StatusConflict, Code: "UNPUSHED_WORK"}))
	assert.Equal(t, cli.ExitGaveUp, client.ExitCode(&client.APIError{Status: http.StatusGatewayTimeout, Code: "WAITED_TOO_LONG"}))
	assert.Equal(t, cli.ExitMachine, client.ExitCode(&client.APIError{Status: http.StatusInternalServerError, Code: "MAC_PROBLEM"}))
	assert.Equal(t, cli.ExitMachine, client.ExitCode(errors.New("dial")))
}

func TestAnErrorOfTheAPIIsItsCode(t *testing.T) {
	err := error(&client.APIError{Status: http.StatusConflict, Code: "UNPUSHED_WORK", Message: "UNPUSHED_WORK: the branch holds 1 commit"})

	require.ErrorIs(t, err, errors.New("UNPUSHED_WORK"))
	require.NotErrorIs(t, err, errors.New("UNCOMMITTED_WORK"))
	assert.Equal(t, "UNPUSHED_WORK: the branch holds 1 commit", err.Error(), "the code once")
}

func TestTheDatabaseOfAnEnvironment(t *testing.T) {
	asked := 0
	c, s := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked > 1 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			write(w, &colonyv1.Error{Code: "SEED_FAILED", Message: "SEED_FAILED: default", ExitCode: cli.ExitFailed})
			return
		}
		write(w, &colonyv1.AskDatabaseResponse{Result: "rows\n", Output: "migrated\n"})
	})

	out, err := c.Database(t.Context(), &colonyv1.AskDatabaseRequest{Folder: "/w", Action: "sql", Arg: "select 1"})
	require.NoError(t, err)
	assert.Equal(t, "rows\n", out.GetResult())
	assert.Equal(t, "migrated\n", out.GetOutput(), "apart")
	assert.Contains(t, s.asked["POST /v1/database"], `"action":"sql"`)

	_, err = c.Database(t.Context(), &colonyv1.AskDatabaseRequest{Folder: "/w", Action: "reset", Arg: ""})
	assert.Equal(t, cli.ExitFailed, client.ExitCode(err), "the exit code the service says")
}

func TestTheProcessesOfAnEnvironment(t *testing.T) {
	c, s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/processes:start":
			write(w, &colonyv1.StartProcessesResponse{Processes: []*colonyv1.Process{{Name: "api", State: "ready"}}})
		case "/v1/processes:list":
			write(w, &colonyv1.ListProcessesResponse{Processes: []*colonyv1.Process{{Name: "api", State: "ready"}}})
		case "/v1/processes:log":
			write(w, &colonyv1.GetProcessLogResponse{Text: "up\n"})
		case "/v1/processes:stop":
			write(w, &colonyv1.StopProcessesResponse{Stopped: []string{"api"}})
		}
	})
	ctx := t.Context()

	started, err := c.StartProcesses(ctx, &colonyv1.StartProcessesRequest{Folder: "/w", Name: ""})
	require.NoError(t, err)
	assert.Equal(t, "api", started[0].GetName())
	all, err := c.Processes(ctx, &colonyv1.ListProcessesRequest{Folder: "/w"})
	require.NoError(t, err)
	assert.Len(t, all, 1)
	log, err := c.ProcessLog(ctx, &colonyv1.GetProcessLogRequest{Folder: "/w", Name: "api", Lines: 5})
	require.NoError(t, err)
	assert.Equal(t, "up\n", log)
	assert.Contains(t, s.asked["POST /v1/processes:log"], `"lines":5`)
	stopped, err := c.StopProcesses(ctx, &colonyv1.StopProcessesRequest{Folder: "/w", Name: "api"})
	require.NoError(t, err)
	assert.Equal(t, []string{"api"}, stopped)

	gone := newClient(t, shortRoot(t))
	for _, call := range []func() error{
		func() error {
			_, err := gone.StartProcesses(ctx, &colonyv1.StartProcessesRequest{Folder: "/w", Name: ""})
			return err
		},
		func() error { _, err := gone.Processes(ctx, &colonyv1.ListProcessesRequest{Folder: "/w"}); return err },
		func() error {
			_, err := gone.ProcessLog(ctx, &colonyv1.GetProcessLogRequest{Folder: "/w", Name: "api", Lines: 0})
			return err
		},
		func() error {
			_, err := gone.StopProcesses(ctx, &colonyv1.StopProcessesRequest{Folder: "/w", Name: ""})
			return err
		},
	} {
		require.ErrorIs(t, call(), client.ErrNotRunning)
	}
}
