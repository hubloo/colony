package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// served is the client of a service of the stack.
func (s *stack) served(t *testing.T) *client.Client {
	t.Helper()
	return apitest.Serve(t, api.Params{Jobs: s.jobs, Queue: s.queue, Envs: s.envs})
}

// colony runs a command of the runs in folder, asking c, the caller having environ.
func colony(t *testing.T, c *client.Client, folder string, environ []string, args ...string) (string, error) {
	t.Helper()
	return colonyWith(t, jobs.Deps{
		Open:    func() (*client.Client, error) { return c, nil },
		Getwd:   func() (string, error) { return folder, nil },
		Environ: func() []string { return environ },
	}, args...)
}

func colonyWith(t *testing.T, d jobs.Deps, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "colony", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(jobs.Commands(d)...)
	root.AddCommand(jobs.ProcessCommands(d)...)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs(args)
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

const passFile = `version: 1
pass: [TOKEN]
commands:
  test: { run: "echo testing $COLONY_ENV $* $TOKEN", cpu: 1, memory: 1g }
  lint: { run: "echo linting; exit 3", cpu: 1, memory: 1g }
  check: [test, lint]
extra:
  deploy: { run: "echo deploying $*", cpu: 1, memory: 1g, pass: [REGION] }
`

func TestTheCommandsOfTheVocabularyRunThroughTheService(t *testing.T) {
	t.Parallel()
	s := newStack(t, passFile, nil)
	dir := s.env(t, "task_1")
	c := s.served(t)
	environ := []string{"TOKEN=t0k3n", "REGION=eu", "OTHER=x"}

	out, err := colony(t, c, dir, environ, "test", "--", "a", "b")
	require.NoError(t, err)
	assert.Contains(t, out, "testing task_1 a b t0k3n\n", "the variables colony.yaml passes reach it")
	assert.Contains(t, out, "test: ok (")
	assert.Contains(t, out, "log: "+filepath.Join(s.paths.Root, "repos", "acme", "api", "logs", "task_1", "test.log"))

	out, err = colony(t, c, dir, environ, "test", "--", "a", "b")
	require.NoError(t, err)
	assert.Contains(t, out, "test: ok, cached (the same files passed in ")

	out, err = colony(t, c, dir, environ, "test", "--no-cache", "a", "b")
	require.NoError(t, err)
	assert.Contains(t, out, "test: ok (", "--no-cache runs it again")

	out, err = colony(t, c, dir, environ, "test", "--", "--help")
	require.NoError(t, err)
	assert.Contains(t, out, "testing task_1 --help", "after --, --help goes to the command")

	out, err = colony(t, c, dir, environ, "lint")
	assert.Equal(t, cli.ExitFailed, cli.Code(err))
	require.ErrorIs(t, err, jobs.ErrCommandFailed)
	assert.Contains(t, out, "lint: failed (exit 3) (")

	out, err = colony(t, c, dir, environ, "run", "deploy", "--no-cache", "--", "now")
	require.NoError(t, err)
	assert.Contains(t, out, "deploying now\n")

	_, err = colony(t, c, dir, environ, "run", "unknown")
	assert.Equal(t, cli.ExitRefused, cli.Code(err))
	require.ErrorContains(t, err, "UNKNOWN_COMMAND")
	_, err = colony(t, c, t.TempDir(), environ, "test")
	assert.Equal(t, cli.ExitRefused, cli.Code(err), "a folder in no environment")
	require.ErrorContains(t, err, "ENV_NOT_FOUND")

	out, err = colony(t, c, dir, environ, "install")
	require.NoError(t, err)
	assert.Equal(t, "nothing to install: colony.yaml has no install\n", out)

	out, err = colony(t, c, dir, environ, "wait", "lint")
	assert.Equal(t, cli.ExitFailed, cli.Code(err), "the end of the last lint")
	assert.Contains(t, out, "lint: failed (exit 3)")
	_, err = colony(t, c, dir, environ, "wait", "build")
	assert.Equal(t, cli.ExitRefused, cli.Code(err))
	require.ErrorContains(t, err, "NOTHING_RUNNING")
}

func TestTheHelpOfAShortcutRunsNothing(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	c := apitest.ServeHandler(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	for _, args := range [][]string{{"test", "-h"}, {"lint", "--help"}, {"test:e2e", "--no-cache", "-h", "--", "x"}} {
		out, err := colony(t, c, "/x", nil, args...)
		require.NoError(t, err, args)
		assert.Contains(t, out, "-h or\n--help prints this and runs nothing", args)
	}
	assert.Zero(t, asked.Load(), "nothing asked of the service")
}

func TestACommandThatGoesOnAndColonyWait(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")
	c := s.served(t)
	d := jobs.Deps{
		Open:  func() (*client.Client, error) { return c, nil },
		Getwd: func() (string, error) { return dir, nil },
		Wait:  100 * time.Millisecond,
	}

	out, err := colonyWith(t, d, "test")
	assert.Equal(t, cli.ExitGaveUp, cli.Code(err), "the client gave up its wait: the command goes on")
	require.ErrorIs(t, err, jobs.ErrGoesOn)
	assert.Contains(t, out, "test: still ")
	assert.Contains(t, out, "→ colony wait test (follows it again; running it again would start it over)\n")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
	d.Wait = 0
	out, err = colonyWith(t, d, "wait", "test")
	require.NoError(t, err)
	assert.Contains(t, out, "second\n")
	assert.Contains(t, out, "test: ok (")
}

func TestColonyQueue(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	c := s.served(t)
	out, err := colony(t, c, "/x", nil, "queue")
	require.NoError(t, err)
	assert.Equal(t, "budget: 0.0 of 4.0 cores, 0g of 8g\nnothing runs nor waits\n", out)

	hold, err := s.queue.Acquire(t.Context(), queue.Run{Env: "task_9", Name: "build", CPU: 4, Memory: gb, Priority: queue.Normal})
	require.NoError(t, err)
	defer hold.Release()
	dir := s.env(t, "task_1")
	_, err = s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return s.queue.Snapshot().Position("task_1", "test") == 1 }, 10*time.Second, 5*time.Millisecond)

	out, err = colony(t, c, "/x", nil, "queue")
	require.NoError(t, err)
	assert.Contains(t, out, "budget: 4.0 of 4.0 cores, 1g of 8g\n")
	assert.Contains(t, out, "running  task_9 build  4.0 cores 1g  for ")
	assert.Contains(t, out, "waiting  1. task_1 test  1.0 cores 1g  for ")

	out, err = colony(t, c, "/x", nil, "queue", "--json")
	require.NoError(t, err)
	var q colonyv1.QueueSnapshot
	require.NoError(t, protojson.Unmarshal([]byte(out), &q))
	require.Len(t, q.GetWaiting(), 1)
	assert.Equal(t, "test", q.GetWaiting()[0].GetCommand())
	assert.NotEmpty(t, q.GetWaiting()[0].GetId())
}

// line writes a line of the answer to a run.
func line(w http.ResponseWriter, msg proto.Message) {
	data, _ := protojson.Marshal(msg)
	_, _ = w.Write(append(data, '\n'))
	_ = http.NewResponseController(w).Flush()
}

func output(text string) *colonyv1.RunCommandResponse {
	return &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_Output{Output: &colonyv1.RunOutput{Text: text}}}
}

func ended() *colonyv1.RunCommandResponse {
	return &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_End{End: &colonyv1.RunEnd{
		Results: []*colonyv1.CommandResult{{Name: "test", Started: true}},
	}}}
}

// lose ends the answer as a service that stops: the connection closes.
func lose(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// versioned answers the version of the service, and the other requests with h.
func versioned(h http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/version", func(w http.ResponseWriter, _ *http.Request) {
		line(w, &colonyv1.GetVersionResponse{Version: "v1.0.0", ApiVersions: []string{client.APIVersion}})
	})
	mux.HandleFunc("/", h)
	return mux
}

func TestACommandTheServiceLostRunsAgain(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) == 1 {
			line(w, output("started\n"))
			lose(w)
			return
		}
		line(w, output("ran\n"))
		line(w, ended())
	}))

	out, err := colony(t, c, "/x", nil, "test")

	require.NoError(t, err)
	assert.Contains(t, out, "started\n\n[colony: the service started again while test ran; test runs again]\nran\n")
	assert.Equal(t, int32(2), asked.Load())
}

func TestACommandWaitingWhenTheServiceStoppedRunsAgain(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) == 1 {
			// It waited for a place, said nothing yet, when the service stopped.
			lose(w)
			return
		}
		line(w, ended())
	}))

	out, err := colony(t, c, "/x", nil, "test")

	require.NoError(t, err)
	assert.Contains(t, out, "test runs again")
	assert.Equal(t, int32(2), asked.Load())
}

func TestACommandRunsAgainAFewTimesOnly(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		lose(w) // it stops on it, every time
	}))

	_, err := colony(t, c, "/x", nil, "test")

	assert.Equal(t, cli.ExitMachine, cli.Code(err))
	require.ErrorIs(t, err, client.ErrServiceLost)
	assert.Equal(t, int32(1+jobs.RunsAgain), asked.Load(), "never for ever")
}

func TestAWaitTheServiceLostSaysToRunItAgain(t *testing.T) {
	t.Parallel()
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		line(w, output("half\n"))
		lose(w)
	}))

	out, err := colony(t, c, "/x", nil, "wait", "test")

	assert.Equal(t, cli.ExitMachine, cli.Code(err))
	assert.Contains(t, out, "half\n")
	assert.Contains(t, out, "test stopped with it")
	assert.Contains(t, out, jobs.StoppedHint)
}

func TestARunEndingWithAnErrorGivesItsExitCode(t *testing.T) {
	t.Parallel()
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		line(w, &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_End{End: &colonyv1.RunEnd{
			Error: &colonyv1.Error{Code: "WAITED_TOO_LONG", Message: "wait for test: WAITED_TOO_LONG"}, ExitCode: cli.ExitGaveUp,
		}}})
	}))
	_, err := colony(t, c, "/x", nil, "test")
	assert.Equal(t, cli.ExitGaveUp, cli.Code(err))
	require.ErrorContains(t, err, "WAITED_TOO_LONG")

	c = apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		line(w, &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_End{End: &colonyv1.RunEnd{
			Error: &colonyv1.Error{Code: "MAC_PROBLEM", Message: "a service that gives no code"},
		}}})
	}))
	_, err = colony(t, c, "/x", nil, "test")
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
}

func TestTheCommandsWhenTheServiceCannotBeReached(t *testing.T) {
	t.Parallel()
	broken := jobs.Deps{
		Open:  func() (*client.Client, error) { return nil, errors.New("INVALID_ROOT") },
		Getwd: func() (string, error) { return "/x", nil },
	}
	noFolder := jobs.Deps{
		Open:  func() (*client.Client, error) { return nil, errors.New("not asked") },
		Getwd: func() (string, error) { return "", os.ErrPermission },
	}
	for _, args := range [][]string{{"test"}, {"run", "test"}, {"install", "--update"}, {"wait", "test"}, {"queue"}} {
		_, err := colonyWith(t, broken, args...)
		assert.Equal(t, cli.ExitMachine, cli.Code(err), args)
		if args[0] != "queue" {
			_, err = colonyWith(t, noFolder, args...)
			assert.Equal(t, cli.ExitMachine, cli.Code(err), args)
		}
	}
	gone, err := client.New(client.Options{Root: shortRoot(t)})
	require.NoError(t, err)
	_, err = colony(t, gone, "/x", nil, "queue")
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "no service")
}

func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestColonyQueueSaysABudgetIsProvisional(t *testing.T) {
	t.Parallel()
	q := queue.NewProvisional(queue.Budget{CPU: 2, Memory: 4 * gb}, time.Now)
	c := apitest.Serve(t, api.Params{Queue: q})

	out, err := colony(t, c, "/x", nil, "queue")

	require.NoError(t, err)
	assert.Equal(t, "budget: 0.0 of 2.0 cores, 0g of 4g (provisional: the Mac is being measured)\nnothing runs nor waits\n", out)
}

func TestACommandOfExtraTheServiceLostIsTheCallersToRunAgain(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		line(w, output("seeding\n"))
		lose(w)
	}))

	for _, args := range [][]string{{"run", "seed"}, {"install"}} {
		asked.Store(0)
		out, err := colony(t, c, "/x", nil, args...)

		assert.Equal(t, cli.ExitMachine, cli.Code(err), args)
		assert.Contains(t, out, "stopped with it", args)
		assert.Contains(t, out, jobs.RunAgainHint, args)
		assert.Equal(t, int32(1), asked.Load(), "it ran part way: never twice by itself")
	}
}

func TestACommandOfExtraThatNeverStartedRunsAgain(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) == 1 {
			lose(w) // waiting for its place
			return
		}
		line(w, ended())
	}))

	out, err := colony(t, c, "/x", nil, "run", "seed")

	require.NoError(t, err)
	assert.Contains(t, out, "seed runs again")
}

func TestACallerThatStopsFollowingLeavesTheCommandRunning(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, r *http.Request) {
		line(w, output("started\n"))
		cancel() // the caller presses Ctrl-C
		<-r.Context().Done()
	}))
	root := &cobra.Command{Use: "colony", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(jobs.Commands(jobs.Deps{
		Open: func() (*client.Client, error) { return c, nil }, Getwd: func() (string, error) { return "/x", nil },
	})...)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"test"})

	err := root.ExecuteContext(ctx)

	assert.Equal(t, cli.ExitGaveUp, cli.Code(err))
	require.ErrorIs(t, err, jobs.ErrGoesOn)
	assert.Contains(t, out.String(), "[colony: test goes on in the service]\n→ colony wait test")
}

func TestColonyBuildOfATargetAsksTheTarget(t *testing.T) {
	t.Parallel()
	var asked []string
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req colonyv1.RunCommandRequest
		_ = protojson.Unmarshal(body, &req)
		asked = append(asked, req.GetCommand()+" "+strings.Join(req.GetArgs(), " "))
		line(w, ended())
	}))
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "colony.yaml"), []byte(`version: 1
builds:
  cli: { run: "go build -o bin/cli ./cmd/cli", inputs: ["**/*.go"], output: bin/cli, cpu: 1, memory: 1g }
commands:
  build: { run: "go build ./...", cpu: 1, memory: 1g }
  check: [build]
`), 0o600))

	for _, args := range [][]string{{"build", "cli"}, {"build", "./cmd"}, {"build", "--", "cli"}} {
		_, err := colony(t, c, dir, nil, args...)
		require.NoError(t, err, args)
	}

	assert.Equal(t, []string{"build:cli ", "build ./cmd", "build cli"}, asked)
}

func TestColonyStartPsLogsAndStop(t *testing.T) {
	t.Parallel()
	s := newStack(t, processFile, nil)
	dir := s.env(t, "task_1")
	j, _ := withProcesses(t, s)
	c := apitest.Serve(t, api.Params{Jobs: j})
	d := jobs.Deps{Open: func() (*client.Client, error) { return c, nil }, Getwd: func() (string, error) { return dir, nil }}
	run := func(args ...string) (string, error) {
		t.Helper()
		return colonyWith(t, d, args...)
	}

	out, err := run("ps")
	require.NoError(t, err)
	assert.Equal(t, "no process: colony start\n", out)

	out, err = run("start")
	require.NoError(t, err)
	assert.Contains(t, out, "api            ready")
	assert.Contains(t, out, "log: ")

	out, err = run("ps")
	require.NoError(t, err)
	assert.Contains(t, out, "api            ready")
	out, err = run("ps", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"name":"api"`)

	out, err = run("logs", "api", "-n", "5")
	require.NoError(t, err)
	assert.Equal(t, "up\n", out)
	_, err = run("logs", "nope")
	assert.Equal(t, cli.ExitRefused, cli.Code(err))

	out, err = run("stop", "api")
	require.NoError(t, err)
	assert.Contains(t, out, "stopped ")
	out, err = run("stop", "api")
	require.NoError(t, err)
	assert.Equal(t, "nothing to stop\n", out)
}

func TestColonyStartWhenTheServiceCannotBeReached(t *testing.T) {
	t.Parallel()
	gone, err := client.New(client.Options{Root: shortRoot(t)})
	require.NoError(t, err)
	d := jobs.Deps{Open: func() (*client.Client, error) { return gone, nil }, Getwd: func() (string, error) { return "/x", nil }}
	for _, args := range [][]string{{"start"}, {"ps"}, {"logs", "api"}, {"stop"}} {
		_, err := colonyWith(t, d, args...)
		assert.Equal(t, cli.ExitMachine, cli.Code(err), args)
	}
}
