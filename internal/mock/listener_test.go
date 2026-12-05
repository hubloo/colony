package mock_test

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/mock"
)

// logs is a log the listener and the test write and read at once.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// listening starts a listener of the mocks of environments at addr, stopped at the end of the test.
func listening(t *testing.T, addr string, envs ...mock.Environment) (*mock.Listener, *logs) {
	t.Helper()
	out := &logs{}
	l, err := mock.NewListener(addr, secret, func(context.Context) ([]mock.Environment, error) { return envs, nil }, zerolog.New(out))
	require.NoError(t, err)
	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { _ = l.Stop(context.Background()) })
	return l, out
}

func TestTheListenerAnswersTheMocksAtTheAddressItBound(t *testing.T) {
	t.Parallel()
	dir := worktree(t, map[string]string{
		colonyfile.FileName:       withMocks,
		"mocks/sms/messages.yaml": messages,
		"mocks/push/push.yaml":    "- when: { path: /v1/push }\n  respond: { status: 202 }\n",
	})
	e := mock.Environment{Name: "task-1", Created: made, Worktree: dir}
	l, out := listening(t, "127.0.0.1:0", e)
	require.NoError(t, l.Served())
	assert.NotEqual(t, "127.0.0.1:0", l.Addr(), "the address bound, its port chosen")
	assert.Contains(t, out.String(), `"address":"`+l.Addr()+`"`)

	values, err := l.Values("task-1", made, mustLoad(t, dir))
	require.NoError(t, err)
	assert.Equal(t, mock.URL(l.Addr(), keyOf(t, secret, "task-1"), "sms"), values["services.sms.url"])
	status, _, _ := do(t, http.MethodPost, values["services.sms.url"]+"/v1/accounts/AC1/messages", "application/json", `{"To":"+15551234567"}`)
	assert.Equal(t, http.StatusCreated, status)
	status, _, _ = do(t, http.MethodPost, values["services.push.url"]+"/v1/push", "", "")
	assert.Equal(t, http.StatusAccepted, status)
	status, _, _ = do(t, http.MethodGet, values["services.sms.url"]+"/v1/nothing", "", "")
	assert.Equal(t, http.StatusNotFound, status)

	calls, err := l.Calls(e, []string{"push", "sms"})
	require.NoError(t, err)
	require.Len(t, calls, 3)
	var seen []string
	for _, c := range calls {
		seen = append(seen, c.Mock+" "+c.Method+" "+c.Path+" "+c.Route)
	}
	assert.Equal(t, []string{
		"sms POST /v1/accounts/AC1/messages messages.yaml#2", "push POST /v1/push push.yaml#1", "sms GET /v1/nothing ",
	}, seen, "every mock together, oldest first")

	require.NoError(t, l.Clear(e, []string{"sms"}))
	calls, err = l.Calls(e, []string{"push", "sms"})
	require.NoError(t, err)
	require.Len(t, calls, 1)
	assert.Equal(t, "push", calls[0].Mock)

	l.Forget("task-1", made.Add(time.Second))
	calls, err = l.Calls(e, []string{"push"})
	require.NoError(t, err)
	assert.Len(t, calls, 1, "an environment of the same name made at another time is another one")
	l.Forget("task-1", made)
	calls, err = l.Calls(e, []string{"push"})
	require.NoError(t, err)
	assert.Empty(t, calls, "the calls of an environment gone are forgotten")
}

func TestTheMocksAtAnAddressTakenAreNotServed(t *testing.T) {
	t.Parallel()
	taken, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = taken.Close() })
	addr := taken.Addr().String()

	l, out := listening(t, addr)

	require.ErrorIs(t, l.Served(), mock.ErrNotServed)
	assert.Contains(t, l.Served().Error(), "could not listen at "+addr)
	assert.Contains(t, l.Served().Error(), "COLONY_MOCKS_ADDR")
	assert.Contains(t, out.String(), "the mocks are not served")
	assert.Equal(t, addr, l.Addr(), "the address asked")
	e := mock.Environment{Name: "task-1", Created: made}
	_, err = l.Calls(e, []string{"sms"})
	require.ErrorIs(t, err, mock.ErrNotServed)
	require.ErrorIs(t, l.Clear(e, []string{"sms"}), mock.ErrNotServed)
	_, err = l.Values("task-1", made, &colonyfile.File{Services: map[string]colonyfile.Service{"sms": {Type: "mock", Routes: "mocks/sms"}}})
	require.ErrorIs(t, err, mock.ErrNotServed, "an environment declaring a mock is told at its first command")
	l.Forget("task-1", made)
}

func TestTheMocksAtAnAddressTheMacCannotListenAtSayWhy(t *testing.T) {
	t.Parallel()
	l, out := listening(t, "127.0.0.1:99999")

	require.ErrorIs(t, l.Served(), mock.ErrNotServed)
	assert.Contains(t, l.Served().Error(), "invalid port")
	assert.Contains(t, out.String(), `"error":"listen tcp: address 99999: invalid port"`, "the error itself")
	assert.NotContains(t, out.String(), "taken")
}

func TestAListenerNeedsTheSecretOfTheRoot(t *testing.T) {
	t.Parallel()
	_, err := mock.NewListener("127.0.0.1:0", nil, nil, zerolog.Nop())
	require.ErrorIs(t, err, mock.ErrNoSecret)
	l, err := mock.NewListener("127.0.0.1:0", secret, nil, zerolog.Nop())
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:0", l.Addr(), "the address asked until it is bound")
	require.NoError(t, l.Stop(t.Context()), "never started")
}

func TestTheSecretOfTheMocksIsMadeOnceAndKept(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "colony")

	first, err := mock.LoadSecret(dir)
	require.NoError(t, err)
	assert.Len(t, first, 32)
	info, err := os.Stat(filepath.Join(dir, mock.SecretFile))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	require.NoError(t, os.Chmod(filepath.Join(dir, mock.SecretFile), 0o644))
	again, err := mock.LoadSecret(dir)
	require.NoError(t, err)
	assert.Equal(t, first, again, "kept")
	info, err = os.Stat(filepath.Join(dir, mock.SecretFile))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "its owner alone reads it")

	other := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(other, mock.SecretFile), []byte("short"), 0o600))
	_, err = mock.LoadSecret(other)
	require.ErrorIs(t, err, mock.ErrInvalidSecret)
	_, err = mock.LoadSecret(filepath.Join(other, mock.SecretFile, "below"))
	require.Error(t, err, "no folder there")
}

func TestTheModuleServesTheMocksOfTheEnvironmentsOfTheRegistry(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	registry := files.NewRegistry(paths.Registry())
	dir := worktree(t, map[string]string{colonyfile.FileName: withMocks, "mocks/sms/messages.yaml": messages})
	require.NoError(t, registry.Save(env.Record{Name: "task-1", Created: made, Checkouts: []env.Checkout{
		{Repo: "acme/web", Path: t.TempDir(), ReadOnly: true}, {Repo: "acme/api", Path: dir},
	}}))
	require.NoError(t, registry.Save(env.Record{Name: "task-2", Created: made, Checkouts: []env.Checkout{{Repo: "acme/web", Path: dir, ReadOnly: true}}}))
	var l *mock.Listener
	app := fxtest.New(t,
		fx.Supply(config.Config{Root: paths.Root, MocksAddr: "127.0.0.1:0"}, paths, zerolog.Nop()),
		fx.Provide(func() env.Registry { return registry }),
		mock.Module,
		fx.Populate(&l),
	)
	app.RequireStart()
	t.Cleanup(app.RequireStop)

	require.NoError(t, l.Served())
	secret, err := mock.LoadSecret(paths.Colony())
	require.NoError(t, err)
	key, err := mock.Key(secret, "task-1", made)
	require.NoError(t, err)
	status, _, _ := do(t, http.MethodPost, mock.URL(l.Addr(), key, "sms")+"/v1/accounts/AC1/messages", "application/json", `{"To":"+15551234567"}`)
	assert.Equal(t, http.StatusCreated, status, "its own worktree, the one not read only")
	key, err = mock.Key(secret, "task-2", made)
	require.NoError(t, err)
	status, _, body := do(t, http.MethodGet, mock.URL(l.Addr(), key, "sms")+"/v1/messages", "", "")
	assert.Equal(t, http.StatusNotFound, status, "no worktree of its own")
	assert.Contains(t, body, "UNKNOWN_MOCK")
}

func TestTheDefaultAddressOfTheConfigurationIsThatOfTheMocks(t *testing.T) {
	t.Setenv("COLONY_ROOT", "/tmp/colony-root")
	t.Setenv("COLONY_MOCKS_ADDR", "")
	cfg, err := config.Load()
	require.NoError(t, err)
	assert.Equal(t, mock.DefaultAddr, cfg.MocksAddr)
}

func TestTheRegistryThatCannotBeListedIsAProblemOfTheService(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(filepath.Dir(paths.Registry()), 0o700))
	require.NoError(t, os.WriteFile(paths.Registry(), []byte("a file"), 0o600))

	_, err := mock.Registered(files.NewRegistry(paths.Registry()))(t.Context())

	require.ErrorContains(t, err, "the registry")
}
