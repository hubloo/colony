package services_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/services"
)

func natsOnly() *colonyfile.File {
	return &colonyfile.File{Services: map[string]colonyfile.Service{"bus": {Type: "nats", Image: "nats:2.12.1-alpine", Memory: 256 << 20}}}
}

func TestNatsGivesEachEnvironmentItsAccount(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := &fakeContainers{}
	o, _ := options(t, c, natsOnly())
	s := services.New(o)

	one, err := s.Share(ctx, "core", services.Environment{Name: "task_1"}, natsOnly())
	require.NoError(t, err)
	two, err := s.Share(ctx, "core", services.Environment{Name: "task_2"}, natsOnly())
	require.NoError(t, err)
	v1, v2 := one.Values, two.Values
	account := services.Account("task_1")
	assert.Equal(t, account, v1["services.bus.user"])
	assert.NotEqual(t, v1["services.bus.password"], v2["services.bus.password"])
	bus, err := s.Address("core", "bus", 4222)
	require.NoError(t, err)
	assert.Equal(t, "nats://"+account+":"+v1["services.bus.password"]+"@"+bus, v1["services.bus.url"])
	assert.Equal(t, 2, c.called("exec core bus kill -s HUP 1"), "a reload per new account")

	folder := filepath.Join(folderOf(t, s, "core"), "nats", "bus")
	conf, err := os.ReadFile(filepath.Join(folder, "nats.conf"))
	require.NoError(t, err)
	assert.Contains(t, string(conf), "max_memory_store: 128M")
	accounts, err := os.ReadFile(filepath.Join(folder, "accounts.conf"))
	require.NoError(t, err)
	assert.Contains(t, string(accounts), account+`: { jetstream: { max_mem: 64M, max_file: 2G }, users: [ { user: `+account+`, password: "`+v1["services.bus.password"]+`" } ] }`)
	assert.Contains(t, string(accounts), "system_account: SYS")

	// The service of Colony started again: the password of an account stays the same, and the
	// account is not added again.
	o.Containers = c
	again, err := services.New(o).Share(ctx, "core", services.Environment{Name: "task_1"}, natsOnly())
	require.NoError(t, err)
	assert.Equal(t, v1["services.bus.password"], again.Values["services.bus.password"])
	assert.Equal(t, 2, c.called("kill -s HUP"), "no reload for an account kept")

	require.NoError(t, s.Release(ctx, "core", one.Parts))
	assert.Equal(t, 1, c.called("rm -rf /data/jetstream/"+account))
	accounts, err = os.ReadFile(filepath.Join(folder, "accounts.conf"))
	require.NoError(t, err)
	assert.NotContains(t, string(accounts), account+":")
	require.NoError(t, s.Release(ctx, "core", one.Parts), "an account already gone")
}

func TestNatsFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, err := newServices(t, &fakeContainers{failures: map[string]bool{"kill -s HUP": true}}, natsOnly()).
		Share(ctx, "core", services.Environment{Name: "task_1"}, natsOnly())
	require.Error(t, err)

	share, err := newServices(t, &fakeContainers{}, natsOnly()).Share(ctx, "core", services.Environment{Name: "task-1"}, natsOnly())
	require.NoError(t, err)
	assert.Equal(t, services.Account("task-1"), share.Values["services.bus.user"])

	s := newServices(t, &fakeContainers{}, natsOnly())
	share, err = s.Share(ctx, "core", services.Environment{Name: "task_1"}, natsOnly())
	require.NoError(t, err)
	folder := filepath.Join(folderOf(t, s, "core"), "nats", "bus")
	require.NoError(t, os.WriteFile(filepath.Join(folder, "accounts.json"), []byte("{"), 0o600))
	require.Error(t, s.Release(ctx, "core", share.Parts))
	_, err = s.Share(ctx, "core", services.Environment{Name: "task_2"}, natsOnly())
	require.Error(t, err)

	require.NoError(t, os.Remove(filepath.Join(folder, "accounts.json")))
	require.NoError(t, os.Mkdir(filepath.Join(folder, "accounts.json"), 0o700))
	_, err = s.Share(ctx, "core", services.Environment{Name: "task_3"}, natsOnly())
	require.Error(t, err, "a folder stands where the passwords go")

	blocked := newServices(t, &fakeContainers{}, natsOnly())
	require.NoError(t, os.MkdirAll(folderOf(t, blocked, "core"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folderOf(t, blocked, "core"), "nats"), nil, 0o600))
	_, err = blocked.Up(ctx, "core")
	require.Error(t, err)
}
