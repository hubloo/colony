package mock_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/mock"
)

const withMocks = `version: 1
services:
  sms: { type: mock, routes: mocks/sms }
  push: { type: mock, routes: mocks/push }
  db: { type: postgres, image: postgres:18.1-alpine, memory: 1g }
env: { SMS_URL: "${services.sms.url}" }
commands:
  test: { run: go test ./..., cpu: 1, memory: 1g }
  check: [test]
`

// environments are the environments of a Mac, each with its worktree, for the tests of Resolve.
func environments(t *testing.T, worktrees map[string]string) func(context.Context) ([]mock.Environment, error) {
	t.Helper()
	var envs []mock.Environment
	for name, dir := range worktrees {
		envs = append(envs, mock.Environment{Name: name, Created: made, Worktree: dir})
	}
	return func(context.Context) ([]mock.Environment, error) { return envs, nil }
}

// resolve is mock.Resolve with the secret of the tests.
func resolve(t *testing.T, list func(context.Context) ([]mock.Environment, error)) func(context.Context, string, string) (string, string, error) {
	t.Helper()
	routes, err := mock.Resolve(secret, list)
	require.NoError(t, err)
	return routes
}

func TestAMockIsAnsweredFromTheWorktreeOfItsEnvironment(t *testing.T) {
	t.Parallel()
	one := worktree(t, map[string]string{
		colonyfile.FileName:       withMocks,
		"mocks/sms/messages.yaml": "- when: { path: /v1/messages }\n  respond: { body: one }\n",
		"mocks/sms2/a.yaml":       "- when: { path: /v1/messages }\n  respond: { body: moved }\n",
	})
	two := worktree(t, map[string]string{
		colonyfile.FileName:       withMocks,
		"mocks/sms/messages.yaml": "- when: { path: /v1/messages }\n  respond: { body: two }\n",
	})
	srv := &mock.Server{Routes: resolve(t, environments(t, map[string]string{"task-1": one, "task-2": two}))}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	addr := strings.TrimPrefix(ts.URL, "http://")
	values := mock.Values(addr, keyOf(t, secret, "task-1"), mustLoad(t, one))

	_, _, body := do(t, http.MethodGet, values["services.sms.url"]+"/v1/messages", "", "")
	assert.Equal(t, "one", body)
	_, _, body = do(t, http.MethodGet, mock.URL(addr, keyOf(t, secret, "task-2"), "sms")+"/v1/messages", "", "")
	assert.Equal(t, "two", body, "each environment its own worktree")

	moved := strings.Replace(withMocks, "routes: mocks/sms }", "routes: mocks/sms2 }", 1)
	require.NoError(t, os.WriteFile(filepath.Join(one, colonyfile.FileName), []byte(moved), 0o600))
	_, _, body = do(t, http.MethodGet, values["services.sms.url"]+"/v1/messages", "", "")
	assert.Equal(t, "moved", body, "the colony.yaml of the worktree is read at each request")

	for target, want := range map[string]string{
		mock.URL(addr, keyOf(t, secret, "task-3"), "sms") + "/v1/messages": "UNKNOWN_MOCK",
		mock.URL(addr, keyOf(t, secret, "task-1"), "db") + "/v1/messages":  "UNKNOWN_MOCK: db; the colony.yaml of the environment has the mocks push, sms",
		mock.URL(addr, keyOf(t, secret, "task-1"), "mail") + "/x":          "UNKNOWN_MOCK: mail",
	} {
		status, _, body := do(t, http.MethodGet, target, "", "")
		assert.Equal(t, http.StatusNotFound, status, target)
		assert.Contains(t, body, want, target)
	}
	assert.Empty(t, srv.Calls(keyOf(t, secret, "task-3"), "sms"), "a key of no environment keeps nothing")
}

func mustLoad(t *testing.T, dir string) *colonyfile.File {
	t.Helper()
	f, err := colonyfile.Load(filepath.Join(dir, colonyfile.FileName))
	require.NoError(t, err)
	return f
}

func TestAColonyFileThatDoesNotReadIsNeverQuoted(t *testing.T) {
	t.Parallel()
	dir := worktree(t, map[string]string{colonyfile.FileName: "version: 1\nservices: [ the-secret-token\n"})

	_, err := mock.Folder(dir, "sms")

	require.ErrorIs(t, err, mock.ErrUnknownMock)
	assert.Contains(t, err.Error(), "does not read (colony validate)")
	assert.NotContains(t, err.Error(), "the-secret-token")
}

func TestTheEnvironmentsThatCannotBeListedAreAProblemOfTheService(t *testing.T) {
	t.Parallel()
	srv := &mock.Server{Routes: resolve(t, func(context.Context) ([]mock.Environment, error) {
		return nil, errors.New("the registry is locked")
	})}
	rec := httptest.NewRecorder()

	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/m/k/sms/x", nil))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "list the environments: the registry is locked")
}

func TestTheMocksOfAFile(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte(withMocks))
	require.NoError(t, err)

	all, err := mock.Mocks(f, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"push", "sms"}, all)
	one, err := mock.Mocks(f, "sms")
	require.NoError(t, err)
	assert.Equal(t, []string{"sms"}, one)
	_, err = mock.Mocks(f, "db")
	require.ErrorIs(t, err, mock.ErrUnknownMock)
	assert.Equal(t, `UNKNOWN_MOCK: "db"; this repository has the mocks push, sms`, err.Error())

	none := &colonyfile.File{}
	_, err = mock.Mocks(none, "")
	require.ErrorIs(t, err, mock.ErrUnknownMock)
	assert.Equal(t, "UNKNOWN_MOCK: this repository has no mock", err.Error())
	_, err = mock.Mocks(none, "sms")
	assert.Equal(t, `UNKNOWN_MOCK: "sms"; this repository has no mock`, err.Error())
}

func TestTheURLOfEachMockOfAFile(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte(withMocks))
	require.NoError(t, err)
	key := keyOf(t, secret, "task-1")

	assert.Equal(t, map[string]string{
		"services.sms.url":  "http://" + mock.DefaultAddr + "/m/" + key + "/sms",
		"services.push.url": "http://" + mock.DefaultAddr + "/m/" + key + "/push",
	}, map[string]string(mock.Values(mock.DefaultAddr, key, f)), "a container is not a mock")
}

func TestTheCallsOfTheEnvironmentsGoneArePruned(t *testing.T) {
	t.Parallel()
	dir := worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: { path: /x }\n"})
	srv := &mock.Server{Routes: func(context.Context, string, string) (string, string, error) { return dir, "mocks/sms", nil }}
	kept, gone := keyOf(t, secret, "task-1"), keyOf(t, secret, "task-2")
	for _, key := range []string{kept, gone} {
		srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/m/"+key+"/sms/x", nil))
	}

	require.NoError(t, srv.Prune(secret, []mock.Environment{{Name: "task-1", Created: made, Worktree: dir}}))

	assert.Len(t, srv.Calls(kept, "sms"), 1)
	assert.Empty(t, srv.Calls(gone, "sms"))
	require.ErrorIs(t, srv.Prune(nil, nil), mock.ErrNoSecret)
	assert.Len(t, srv.Calls(kept, "sms"), 1, "nothing is pruned without the secret")
}

func TestAnEnvironmentMadeAgainHasNothingOfTheCallsOfTheOneBefore(t *testing.T) {
	t.Parallel()
	dir := worktree(t, map[string]string{
		colonyfile.FileName:       withMocks,
		"mocks/sms/messages.yaml": "- when: { path: /v1/messages }\n  respond: { body: sent }\n",
	})
	before := mock.Environment{Name: "task-1", Created: made, Worktree: dir}
	again := mock.Environment{Name: "task-1", Created: made.Add(time.Hour), Worktree: dir}
	var current atomic.Pointer[[]mock.Environment]
	current.Store(&[]mock.Environment{before})
	srv := &mock.Server{Routes: resolve(t, func(context.Context) ([]mock.Environment, error) { return *current.Load(), nil })}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	addr := strings.TrimPrefix(ts.URL, "http://")
	oldKey, err := before.Key(secret)
	require.NoError(t, err)
	_, _, body := do(t, http.MethodGet, mock.URL(addr, oldKey, "sms")+"/v1/messages", "", "")
	require.Equal(t, "sent", body)

	current.Store(&[]mock.Environment{again})
	newKey, err := again.Key(secret)
	require.NoError(t, err)
	_, _, body = do(t, http.MethodGet, mock.URL(addr, newKey, "sms")+"/v1/calls/"+mock.CallsPath, "", "")
	_, _, calls := do(t, http.MethodGet, mock.URL(addr, newKey, "sms")+"/"+mock.CallsPath, "", "")

	assert.Contains(t, body, "no route of the mock sms")
	assert.Contains(t, calls, `"path":"/v1/calls/_colony/calls"`)
	assert.NotContains(t, calls, `"path":"/v1/messages"`, "the calls of the one before are not its own")
	status, _, _ := do(t, http.MethodGet, mock.URL(addr, oldKey, "sms")+"/v1/messages", "", "")
	assert.Equal(t, http.StatusNotFound, status, "the URL of the one before reaches nothing")
	require.NoError(t, srv.Prune(secret, *current.Load()))
	assert.Empty(t, srv.Calls(oldKey, "sms"), "and its calls are pruned")
}

func TestResolveNeedsTheSecretOfTheRoot(t *testing.T) {
	t.Parallel()
	_, err := mock.Resolve(nil, func(context.Context) ([]mock.Environment, error) { return nil, nil })

	require.ErrorIs(t, err, mock.ErrNoSecret)
}

func TestValidateReadsTheRoutesOfTheMocks(t *testing.T) {
	t.Parallel()
	dir := worktree(t, map[string]string{
		"mocks/sms/a.yaml":  "- when: { path: /x }\n",
		"mocks/push/a.yaml": "- when: { path: x }\n",
	})
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "mocks", "link"), 0o750))
	require.NoError(t, os.Symlink(filepath.Join(dir, "mocks", "sms", "a.yaml"), filepath.Join(dir, "mocks", "link", "a.yaml")))
	f := &colonyfile.File{Services: map[string]colonyfile.Service{
		"link":    {Type: "mock", Routes: "mocks/link"},
		"sms":     {Type: "mock", Routes: "mocks/sms"},
		"push":    {Type: "mock", Routes: "mocks/push"},
		"mail":    {Type: "mock", Routes: "mocks/mail"},
		"outside": {Type: "mock", Routes: "../elsewhere"},
		"nothing": {Type: "mock"},
		"db":      {Type: "postgres", Routes: "mocks/sms"},
	}}

	assert.Equal(t, []colonyfile.Problem{
		{Path: "services.link.routes", Message: "INVALID_MOCK_ROUTES: a.yaml: a link, not a file of its own"},
		{Path: "services.mail.routes", Message: "INVALID_MOCK_ROUTES: mocks/mail: no such folder"},
		{Path: "services.push.routes", Message: "INVALID_MOCK_ROUTES: a.yaml#1: when.path must start with /"},
	}, mock.RouteProblems(dir, f), "a folder outside, none, and the routes of a container are problems of the file")
}
