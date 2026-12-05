package jobs_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/generated"
	generatedfiles "github.com/hubloo/colony/internal/generated/files"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/vars"
)

const mocksFile = `version: 1
services:
  sms: { type: mock, routes: mocks/sms }
generated:
  OTP_SEED: { format: hex, bytes: 16, scope: env }
env:
  SMS_API_URL: ${services.sms.url}
  OTP_SEED: ${generated.OTP_SEED}
commands:
  test: { run: 'echo "url $SMS_API_URL"', cpu: 1, memory: 256m }
  check: [test]
`

const smsRoutes = `- when: { method: POST, path: /v1/messages }
  respond: { status: 201, json: { sid: SM1 } }
`

// withMocks wires the mocks and the generated values of a service into s, as the service does:
// the listener of its root on a port of its own, stopped at the end of the test.
func withMocks(t *testing.T, s *stack) (*mock.Listener, generated.Store) {
	t.Helper()
	secret, err := mock.LoadSecret(s.paths.Colony())
	require.NoError(t, err)
	l, err := mock.NewListener("127.0.0.1:0", secret, mock.Registered(s.envs.Registry), zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { _ = l.Stop(context.Background()) })
	store := generatedfiles.New(s.paths.Generated())
	s.runner.Values = jobs.MockValues(jobs.Values(s.envs, store, nil, nil), s.envs.Registry, l)
	s.envs.Removed = jobs.Forgetting(s.envs.Removed, l, store, zerolog.Nop())
	return l, store
}

func post(t *testing.T, url string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(`{}`))
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestTheCommandsOfAnEnvironmentReachItsMocks(t *testing.T) {
	t.Parallel()
	s := newStack(t, mocksFile, map[string]string{"mocks/sms/messages.yaml": smsRoutes})
	var left []string
	var leftOf func() []string
	told := s.envs.Removed
	s.envs.Removed = func(rec env.Record) {
		left = leftOf()
		told(rec)
	}
	l, store := withMocks(t, s)
	dir := s.env(t, "task_1")

	f := s.runToEnd(t, dir, "test")

	require.NoError(t, f.end.Err, f.out)
	require.Zero(t, f.end.Results[len(f.end.Results)-1].ExitCode, f.out)
	e, file, err := s.jobs.MockEnvironment(filepath.Join(dir, "mocks"))
	require.NoError(t, err)
	assert.Equal(t, "task_1", e.Name)
	assert.Equal(t, dir, e.Worktree)
	urls, err := l.Values(e.Name, e.Created, file)
	require.NoError(t, err)
	url := urls["services.sms.url"]
	assert.Equal(t, "url "+url+"\n", f.out, "at the address the listener bound")
	assert.Equal(t, http.StatusCreated, post(t, url+"/v1/messages"))
	calls, err := l.Calls(e, []string{"sms"})
	require.NoError(t, err)
	require.Len(t, calls, 1)
	assert.Equal(t, "messages.yaml#1", calls[0].Route)
	names, err := generated.List(t.Context(), store, env.DefaultWorkspace)
	require.NoError(t, err)
	assert.Equal(t, []string{"OTP_SEED"}, names.Envs["task_1"])
	leftOf = func() []string {
		calls, err := l.Calls(e, []string{"sms"})
		require.NoError(t, err)
		names, err := generated.List(context.Background(), store, env.DefaultWorkspace)
		require.NoError(t, err)
		var left []string
		for _, c := range calls {
			left = append(left, "call "+c.Path)
		}
		return append(left, names.Envs["task_1"]...)
	}

	require.NoError(t, s.envs.Remove(t.Context(), "task_1", false))

	calls, err = l.Calls(e, []string{"sms"})
	require.NoError(t, err)
	assert.Empty(t, calls, "the calls of an environment removed are forgotten")
	names, err = generated.List(t.Context(), store, env.DefaultWorkspace)
	require.NoError(t, err)
	assert.Empty(t, names.Envs, "and its own generated values")
	assert.Contains(t, s.events.lines(), "removed task_1", "the environments removed are told still")
	assert.Empty(t, left, "told once nothing of it is left")
	assert.Equal(t, http.StatusNotFound, post(t, url+"/v1/messages"), "its mocks are gone")
}

func TestBaseReachesNoMock(t *testing.T) {
	t.Parallel()
	s := newStack(t, mocksFile, map[string]string{"mocks/sms/messages.yaml": smsRoutes})
	l, _ := withMocks(t, s)
	f := &colonyfile.File{Services: map[string]colonyfile.Service{"sms": {Type: "mock", Routes: "mocks/sms"}}}
	none := func(context.Context, run.Environment, *colonyfile.File) (vars.Values, error) {
		return vars.Values{"a": "1"}, nil
	}
	values := jobs.MockValues(none, s.envs.Registry, l)

	for _, e := range []run.Environment{
		{Name: env.BaseName(repo), Repo: repo.String(), Trusted: true},
		{Name: "no_record", Repo: repo.String()},
		{Name: "Not A Name", Repo: repo.String()},
	} {
		got, err := values(t.Context(), e, f)
		require.NoError(t, err)
		assert.Equal(t, vars.Values{"a": "1"}, got, e.Name)
	}
	got, err := values(t.Context(), run.Environment{Name: "no_record"}, &colonyfile.File{})
	require.NoError(t, err)
	assert.Equal(t, vars.Values{"a": "1"}, got, "no mock, nothing to look up")

	failing := jobs.MockValues(func(context.Context, run.Environment, *colonyfile.File) (vars.Values, error) {
		return nil, errors.New("services down")
	}, s.envs.Registry, l)
	_, err = failing(t.Context(), run.Environment{Name: "task_1"}, f)
	require.EqualError(t, err, "services down")
}

func TestACommandRefusedForItsMocksClaimsNothing(t *testing.T) {
	t.Parallel()
	s := newStack(t, mocksFile, map[string]string{"mocks/sms/messages.yaml": smsRoutes})
	held, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })
	secret, err := mock.LoadSecret(s.paths.Colony())
	require.NoError(t, err)
	l, err := mock.NewListener(held.Addr().String(), secret, mock.Registered(s.envs.Registry), zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { _ = l.Stop(context.Background()) })
	s.env(t, "task_1")
	asked := 0
	inner := func(context.Context, run.Environment, *colonyfile.File) (vars.Values, error) {
		asked++
		return vars.Values{"a": "1"}, nil
	}
	values := jobs.MockValues(inner, s.envs.Registry, l)
	f := &colonyfile.File{Services: map[string]colonyfile.Service{"sms": {Type: "mock", Routes: "mocks/sms"}}}

	_, err = values(t.Context(), run.Environment{Name: "task_1", Repo: repo.String()}, f)

	require.ErrorIs(t, err, mock.ErrNotServed)
	assert.Zero(t, asked, "refused before its services and its generated values are made")
	got, err := values(t.Context(), run.Environment{Name: env.BaseName(repo), Repo: repo.String(), Trusted: true}, f)
	require.NoError(t, err, "base/ reaches no mock: the mocks not served refuse nothing of it")
	assert.Equal(t, vars.Values{"a": "1"}, got)
	got, err = values(t.Context(), run.Environment{Name: "task_1", Repo: repo.String()}, &colonyfile.File{})
	require.NoError(t, err, "nor a file without a mock")
	assert.Equal(t, vars.Values{"a": "1"}, got)
}

func TestTheMocksOfAnEnvironmentThatCannotBeRead(t *testing.T) {
	t.Parallel()
	s := newStack(t, mocksFile, map[string]string{"mocks/sms/messages.yaml": smsRoutes})
	l, _ := withMocks(t, s)
	dir := s.env(t, "task_1")

	_, _, err := s.jobs.MockEnvironment(t.TempDir())
	require.ErrorIs(t, err, env.ErrEnvNotFound)

	require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte("version: [\n"), 0o600))
	_, _, err = s.jobs.MockEnvironment(dir)
	require.ErrorContains(t, err, "the colony.yaml of task_1")

	require.NoError(t, os.WriteFile(filepath.Join(s.paths.Registry(), "task_1.json"), []byte("{"), 0o600))
	values := jobs.MockValues(jobs.Values(s.envs, nil, nil, nil), s.envs.Registry, l)
	_, err = values(t.Context(), run.Environment{Name: "task_1", Repo: repo.String()}, &colonyfile.File{
		Services: map[string]colonyfile.Service{"sms": {Type: "mock", Routes: "mocks/sms"}},
	})
	require.Error(t, err, "a record that does not read is no environment without one")
}

func TestForgettingAnEnvironmentRemovedNeedsNothingOfIt(t *testing.T) {
	t.Parallel()
	rec := env.Record{Name: "task_1", Created: time.Now(), Workspace: "shop"}
	var told []string
	jobs.Forgetting(func(rec env.Record) { told = append(told, rec.Name) }, nil, nil, zerolog.Nop())(rec)
	jobs.Forgetting(nil, nil, generatedfiles.New(t.TempDir()), zerolog.Nop())(env.Record{Name: "task_1"})
	assert.Equal(t, []string{"task_1"}, told)

	file := filepath.Join(t.TempDir(), "a file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	var logs strings.Builder
	jobs.Forgetting(nil, nil, generatedfiles.New(filepath.Join(file, "generated")), zerolog.New(&logs))(rec)
	assert.Contains(t, logs.String(), "forget the values generated for an environment removed", "logged, never keeping it")
}
