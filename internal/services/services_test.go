package services_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/services"
)

const gb = colonyfile.Memory(1 << 30)

func file() *colonyfile.File {
	return &colonyfile.File{Services: map[string]colonyfile.Service{
		"db":     {Type: "postgres", Image: "postgres:18.1-alpine", Memory: gb, Extensions: []string{"pg_trgm"}, Args: []string{"-c", "max_locks_per_transaction=128"}},
		"cache":  {Type: "redis", Image: "redis:7.4-alpine", Memory: 256 << 20},
		"queue":  {Type: "amqp", Image: "cloudamqp/lavinmq:2.9.3", Memory: 128 << 20},
		"files":  {Type: "s3", Image: "dxflrs/garage:v2.1.0", Memory: 256 << 20},
		"mail":   {Type: "smtp", Image: "axllent/mailpit:v1.32.0", Memory: 64 << 20},
		"bus":    {Type: "nats", Image: "nats:2.12.1-alpine", Memory: 256 << 20},
		"search": {Type: "container", Image: "getmeili/meilisearch:v1.20.0", Port: 7700, Isolation: "shared", Memory: 2 * gb, Env: map[string]string{"A": "1"}, Args: []string{"--x"}},
		"sms":    {Type: "mock", Routes: "mocks/sms"},
	}}
}

func garageReady() map[string]string {
	return map[string]string{
		"garage layout show": "No nodes currently have a role in the cluster.",
		"garage node id":     "cd9ae0bd@127.0.0.1:3901",
		"garage key create":  "==== ACCESS KEY INFORMATION ====\nKey ID:              GK123\nSecret key:          s3cr3t\n",
	}
}

// fresh is a fake whose Garage holds no key yet.
func fresh() *fakeContainers {
	return &fakeContainers{outputs: garageReady(), failures: map[string]bool{"key info": true}}
}

// task_1 is the environment of the tests, and the names of its parts.
var (
	env1     = services.Environment{Name: "task_1", Repo: "acme/api", Redis: 7}
	db1      = services.Database("task_1")
	bucket1  = services.Bucket("task_1")
	account1 = services.Account("task_1")
)

func TestShare(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := fresh()
	o, r := options(t, c, file())
	s := services.New(o)
	share, err := s.Share(ctx, "shop", env1, file())
	require.NoError(t, err)
	v := share.Values

	at := func(service string, port int) string {
		address, err := s.Address("shop", service, port)
		require.NoError(t, err)
		return address
	}
	db := at("db", 5432)
	assert.Regexp(t, `^127\.0\.0\.1:3\d{4}$`, db, "on the loopback, never an address of the local network")
	assert.Equal(t, "127.0.0.1", v["services.db.host"])
	assert.Equal(t, strings.TrimPrefix(db, "127.0.0.1:"), v["services.db.port"])
	assert.Equal(t, "postgres://colony:colony-local@"+db+"/"+db1, v["services.db.url"])
	assert.Equal(t, db1, v["services.db.database"])
	assert.Equal(t, "redis://"+at("cache", 6379)+"/7", v["services.cache.url"])
	assert.Equal(t, "7", v["services.cache.database"])
	assert.Equal(t, "task_1:", v["services.cache.prefix"])
	assert.Equal(t, "amqp://colony:colony-local@"+at("queue", 5672)+"/task_1", v["services.queue.url"])
	assert.Equal(t, "http://"+at("files", 3900), v["services.files.endpoint"])
	assert.Equal(t, bucket1, v["services.files.bucket"])
	assert.Equal(t, "GK123", v["services.files.access_key"])
	assert.Equal(t, "s3cr3t", v["services.files.secret_key"])
	assert.Equal(t, "garage", v["services.files.region"])
	assert.Equal(t, "smtp://task_1:colony@"+at("mail", 1025), v["services.mail.url"])
	assert.NotEqual(t, at("mail", 1025), at("mail", 8025), "the API of Mailpit has its own")
	assert.Equal(t, "http://"+at("search", 7700), v["services.search.url"])
	assert.NotContains(t, v, "services.sms.url", "a mock is no container")

	parts := []services.Part{
		{Service: "bus", Type: "nats", Name: account1},
		{Service: "cache", Type: "redis", Name: "7"},
		{Service: "db", Type: "postgres", Name: db1},
		{Service: "files", Type: "s3", Name: bucket1},
		{Service: "mail", Type: "smtp", Name: "task_1"},
		{Service: "queue", Type: "amqp", Name: "task_1"},
	}
	assert.Equal(t, parts, share.Parts, "the parts it holds; none of a shared container")
	assert.ElementsMatch(t, parts, r.held(), "kept on its record")

	again := services.New(services.Options{Paths: o.Paths, Containers: &fakeContainers{outputs: garageReady()}, Workspaces: o.Workspaces})
	_, err = again.Up(ctx, "shop")
	require.NoError(t, err)
	kept, err := again.Address("shop", "db", 5432)
	require.NoError(t, err)
	assert.Equal(t, db, kept, "a service keeps its port")
	_, err = again.Up(ctx, "acme")
	require.NoError(t, err)
	other, err := again.Address("acme", "db", 5432)
	require.NoError(t, err)
	assert.NotEqual(t, db, other, "another workspace never takes it")

	assert.Equal(t, 1, c.called("up shop"))
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`"`))
	assert.Equal(t, 1, c.called("CREATE EXTENSION IF NOT EXISTS pg_trgm"))
	assert.Equal(t, 1, c.called("lavinmqctl add_user colony"))
	assert.Equal(t, 1, c.called("lavinmqctl add_vhost task_1"))
	assert.Equal(t, 1, c.called("layout assign --zone colony --capacity 100G cd9ae0bd"))
	assert.Equal(t, 1, c.called("bucket allow --read --write --owner "+bucket1+" --key "+bucket1))

	// A second command of the environment makes nothing again.
	_, err = s.Share(ctx, "shop", env1, file())
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("up shop"))
	assert.Equal(t, 1, c.called(`CREATE DATABASE`))
	assert.Equal(t, 1, c.called("garage key create"))

	config, err := os.ReadFile(filepath.Join(folderOf(t, s, "shop"), "garage.toml"))
	require.NoError(t, err)
	assert.Contains(t, string(config), `s3_region = "garage"`)
}

func TestAWorkspaceOfMocksAloneNeedsNoEngine(t *testing.T) {
	t.Parallel()
	c := &fakeContainers{}
	mocks := &colonyfile.File{Services: map[string]colonyfile.Service{"sms": {Type: "mock", Routes: "mocks/sms"}}}
	o, r := options(t, c, mocks)
	s := services.New(o)

	declared, err := s.Up(t.Context(), "shop")
	require.NoError(t, err)
	share, err := s.Share(t.Context(), "shop", env1, mocks)
	require.NoError(t, err)

	assert.Empty(t, declared, "a mock is no container")
	assert.Empty(t, share.Values, "the service of Colony answers a mock, not the engine")
	assert.Empty(t, share.Parts)
	assert.Empty(t, r.held())
	assert.Zero(t, c.called(""), "the engine of containers is never asked")
}

func TestTheProjectOfAWorkspace(t *testing.T) {
	t.Parallel()
	c := fresh()
	s := newServices(t, c, file())
	_, err := s.Up(t.Context(), "shop")
	require.NoError(t, err)
	p := c.lastProject()
	assert.Equal(t, "shop", p.Workspace)
	assert.Equal(t, folderOf(t, s, "shop"), p.Folder)
	byName := map[string]services.Container{}
	for _, container := range p.Containers {
		byName[container.Name] = container
	}
	assert.Len(t, byName, 7, "every container; never a mock")

	db := byName["db"]
	assert.Equal(t, "postgres:18.1-alpine", db.Image)
	assert.Equal(t, "colony", db.Env["POSTGRES_USER"])
	assert.Contains(t, db.Command, "max_connections=1000")
	assert.Contains(t, db.Command, "max_locks_per_transaction=128")
	assert.Equal(t, []services.Mount{{Source: p.Folder + "/data/db", Target: "/var/lib/postgresql"}}, db.Mounts)
	assert.Equal(t, []string{"pg_isready", "-h", "127.0.0.1", "-U", "colony", "-d", "colony"}, db.Ready,
		"over TCP, never the socket the server initialising a new cluster answers on")
	require.Len(t, db.Ports, 1)
	assert.Equal(t, 5432, db.Ports[0].Container)
	assert.Equal(t, "acme/api", db.Labels[services.LabelRepos])

	assert.Contains(t, byName["cache"].Command, "allkeys-lru")
	assert.Contains(t, byName["cache"].Command, "230mb", "nine tenths of its memory")
	assert.Equal(t, []services.Mount{{Source: p.Folder + "/data/queue", Target: "/var/lib/lavinmq"}}, byName["queue"].Mounts)
	assert.Contains(t, byName["files"].Mounts, services.Mount{Source: p.Folder + "/garage.toml", Target: "/etc/garage.toml", ReadOnly: true})
	assert.Equal(t, "1", byName["mail"].Env["MP_SMTP_AUTH_ACCEPT_ANY"])
	assert.Len(t, byName["mail"].Ports, 2, "its SMTP and its API")
	assert.Equal(t, []string{"-c", "/etc/colony-nats/nats.conf"}, byName["bus"].Command)
	search := byName["search"]
	assert.Equal(t, map[string]string{"A": "1"}, search.Env)
	assert.Equal(t, []string{"--x"}, search.Command)
	assert.Equal(t, 2*gb, search.Memory)
	assert.Empty(t, search.Ready, "any image: ready once it runs")
}

func TestThePartsARecordHoldsAreTakenUp(t *testing.T) {
	t.Parallel()
	c := &fakeContainers{outputs: map[string]string{
		"garage layout show":      "Current cluster layout version: 1",
		"datname = '" + db1 + "'": "1",
		"garage key info":         "Key ID: GK9\nSecret key: old\n",
	}}
	o, r := options(t, c, file())
	for _, p := range []services.Part{{Service: "db", Type: "postgres", Name: db1}, {Service: "files", Type: "s3", Name: bucket1}} {
		require.NoError(t, r.Provisioned(t.Context(), "task_1", []services.Part{p}))
	}
	share, err := services.New(o).Share(t.Context(), "shop", env1, file())
	require.NoError(t, err)
	assert.Equal(t, "GK9", share.Values["services.files.access_key"])
	assert.Equal(t, 0, c.called("CREATE DATABASE"))
	assert.Equal(t, 0, c.called("DROP DATABASE"), "its own database, kept")
	assert.Equal(t, 0, c.called("layout assign"))
	assert.Equal(t, 0, c.called("bucket create"))
	assert.Equal(t, 0, c.called("bucket delete"))
}

func TestALeftoverOfAnotherEnvironmentIsGivenBackBeforeItIsTaken(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	only := &colonyfile.File{Services: map[string]colonyfile.Service{"db": file().Services["db"]}}
	// A database of a task_1 gone, whose record is gone with it.
	pg := &cluster{databases: map[string]bool{db1: true}}
	c := &fakeContainers{answer: pg.answer}
	o, r := options(t, c, only)
	_, err := services.New(o).Share(ctx, "shop", env1, only)
	require.NoError(t, err)
	assert.Equal(t, 1, c.called(`DROP DATABASE IF EXISTS "`+db1+`"`), "the leftover given back")
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`"`), "then its own made")
	assert.Equal(t, []services.Part{{Service: "db", Type: "postgres", Name: db1}}, r.held())

	// The service of Colony started again: the database the record holds is taken up as it is.
	_, err = services.New(o).Share(ctx, "shop", env1, only)
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("DROP DATABASE"))
	assert.Equal(t, 1, c.called("CREATE DATABASE"))

	c = &fakeContainers{failures: map[string]bool{"DROP DATABASE": true}}
	_, err = newServices(t, c, only).Share(ctx, "shop", env1, only)
	require.ErrorContains(t, err, "give back what "+db1+" holds before task_1 takes it")
}

func TestNoServices(t *testing.T) {
	t.Parallel()
	c := &fakeContainers{}
	s := newServices(t, c, &colonyfile.File{})
	share, err := s.Share(t.Context(), "shop", env1, &colonyfile.File{})
	require.NoError(t, err)
	assert.Empty(t, share.Values)
	assert.Empty(t, share.Parts)
	declared, err := s.Up(t.Context(), "shop")
	require.NoError(t, err)
	assert.Empty(t, declared)
	assert.Empty(t, c.calls)
}

func TestAServiceNotOnMain(t *testing.T) {
	t.Parallel()
	main := &colonyfile.File{Services: map[string]colonyfile.Service{"cache": file().Services["cache"]}}
	branch := &colonyfile.File{Services: map[string]colonyfile.Service{"db": file().Services["db"]}}
	_, err := newServices(t, fresh(), main).Share(t.Context(), "shop", env1, branch)
	require.ErrorIs(t, err, services.ErrNotOnMain)
}

func TestFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, failing := range []string{
		"up shop", "lavinmqctl add_user", "lavinmqctl set_user_tags", "garage layout show",
		"garage node id", "layout assign", "layout apply", "datname", "CREATE DATABASE",
		"CREATE EXTENSION", "add_vhost", "set_permissions", "bucket create", "key create", "bucket allow",
	} {
		c := &fakeContainers{outputs: garageReady(), failures: map[string]bool{failing: true, "key info": true}}
		_, err := newServices(t, c, file()).Share(ctx, "shop", env1, file())
		require.Error(t, err, failing)
	}

	c := &fakeContainers{outputs: map[string]string{"garage layout show": "x", "garage key info": "nothing"}}
	_, err := newServices(t, c, file()).Share(ctx, "shop", env1, file())
	require.ErrorIs(t, err, services.ErrGarage)

	o, _ := options(t, &fakeContainers{}, file())
	o.Workspaces = &files{err: errors.New("git down")}
	_, err = services.New(o).Share(ctx, "shop", env1, file())
	require.ErrorContains(t, err, "git down")

	o, _ = options(t, &fakeContainers{}, file())
	o.Paths = machine.Paths{Root: filepath.Join(writeBlocker(t), "x")}
	_, err = services.New(o).Up(ctx, "shop")
	require.Error(t, err)

	for _, name := range []string{"..", "a/b", ""} {
		_, err = newServices(t, fresh(), file()).Share(ctx, name, env1, file())
		require.ErrorIs(t, err, machine.ErrInvalidName, "a workspace never leaves its folder: %q", name)
	}
	s := newServices(t, fresh(), file())
	_, err = s.Address("..", "db", 5432)
	require.ErrorIs(t, err, machine.ErrInvalidName)
	assert.Empty(t, s.Generation(".."))

	o, r := options(t, fresh(), file())
	r.err = errors.New("registry down")
	_, err = services.New(o).Share(ctx, "shop", env1, file())
	require.ErrorContains(t, err, "registry down", "a part not kept on the record is not made")

	bad := file()
	bad.Services["db"] = colonyfile.Service{Type: "postgres", Image: "postgres:18.1", Memory: gb, Extensions: []string{"pg-trgm"}}
	_, err = newServices(t, fresh(), bad).Share(ctx, "shop", env1, bad)
	require.ErrorContains(t, err, "not an identifier")

	odd := services.Environment{Name: "Task-1", Redis: 1}
	_, err = newServices(t, fresh(), file()).Share(ctx, "shop", odd, file())
	require.NoError(t, err, "names are made safe")

	conflict := &files{f: file()}
	o, _ = options(t, fresh(), file())
	o.Workspaces = conflictingFiles{conflict}
	_, err = services.New(o).Up(ctx, "shop")
	require.ErrorIs(t, err, services.ErrConflict)
}

// conflictingFiles gives a second repository naming db with another image.
type conflictingFiles struct{ *files }

func (c conflictingFiles) Files(ctx context.Context, workspace string) (map[string]*colonyfile.File, error) {
	all, _ := c.files.Files(ctx, workspace)
	all["acme/web"] = &colonyfile.File{Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: "postgres:17.6", Memory: gb}}}
	return all, nil
}

func writeBlocker(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	return path
}

// byWorkspace gives the colony.yaml of the repositories of each workspace.
type byWorkspace map[string]map[string]*colonyfile.File

func (b byWorkspace) Files(_ context.Context, workspace string) (map[string]*colonyfile.File, error) {
	files, ok := b[workspace]
	if !ok {
		return nil, errors.New("no workspace " + workspace)
	}
	return files, nil
}

func TestTheMemoryOfTheServicesIsCountedByWorkspace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	api := &colonyfile.File{Services: map[string]colonyfile.Service{
		"db":    {Type: "postgres", Image: "postgres:18.1-alpine", Memory: gb},
		"cache": {Type: "redis", Image: "redis:7.4-alpine", Memory: 512 << 20},
		"sms":   {Type: "mock", Routes: "mocks/sms"},
	}}
	web := &colonyfile.File{Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: "postgres:18.1-alpine", Memory: 2 * gb}}}
	w := byWorkspace{
		"one": {"acme/api": api, "acme/web": web},
		"two": {"acme/other": api},
	}
	memory, err := services.Memory(ctx, w, []string{"one", "two"})
	require.NoError(t, err)
	assert.Equal(t, 2*gb+512<<20+gb+512<<20, memory, "one db of the largest per workspace, each workspace its own, no mock")

	_, err = services.Memory(ctx, w, []string{"three"})
	require.ErrorContains(t, err, "no workspace three")
	conflict := &colonyfile.File{Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: "postgres:17.6", Memory: gb}}}
	_, err = services.Memory(ctx, byWorkspace{"one": {"acme/api": api, "acme/old": conflict}}, []string{"one"})
	require.ErrorIs(t, err, services.ErrConflict)
}

func TestCollectRefusesAConflict(t *testing.T) {
	t.Parallel()
	a := &colonyfile.File{Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: "postgres:18.1", Memory: gb, Extensions: []string{"a"}}}}
	b := &colonyfile.File{Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: "postgres:18.1", Memory: 2 * gb, Extensions: []string{"a", "b"}}}}
	declared, err := services.Collect(map[string]*colonyfile.File{"acme/a": a, "acme/b": b})
	require.NoError(t, err)
	assert.Equal(t, 2*gb, declared["db"].Service.Memory, "the larger memory")
	assert.Equal(t, []string{"a", "b"}, declared["db"].Service.Extensions)
	assert.Equal(t, []string{"acme/a", "acme/b"}, declared["db"].Repos)

	c := &colonyfile.File{Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: "postgres:17.6", Memory: gb}}}
	_, err = services.Collect(map[string]*colonyfile.File{"acme/a": a, "acme/c": c})
	require.ErrorIs(t, err, services.ErrConflict)
}

func TestNames(t *testing.T) {
	t.Parallel()
	assert.Regexp(t, `^t_task_01k8x_[0-9a-f]{10}$`, services.Database("task_01K8x"), "it reads like its environment")
	assert.Regexp(t, `^colony-task-01k8x-[0-9a-f]{10}$`, services.Bucket("task_01K8x"))
	assert.Regexp(t, `^task_01k8x_[0-9a-f]{10}$`, services.Account("task-01K8x"))
	assert.Equal(t, db1, services.Database(env1.Name), "always the same")
	assert.Equal(t, 7700, services.Port(colonyfile.Service{Type: "container", Port: 7700}))
	assert.Equal(t, 5432, services.Port(colonyfile.Service{Type: "postgres"}))
	assert.Equal(t, "default", services.Environment{}.ScenarioOf())
	assert.Equal(t, "heavy", services.Environment{Scenario: "heavy"}.ScenarioOf())

	long := strings.Repeat("a-very-long-name-", 8)
	for _, name := range []string{services.Database(long), services.Account(long), services.Bucket(long)} {
		assert.LessOrEqual(t, len(name), 63, "within the names of Postgres and of S3")
	}
	assert.NotEqual(t, services.Database(long), services.Database(long+"x"), "cut, and still apart")
}

func TestTwoEnvironmentsNeverShareAPart(t *testing.T) {
	t.Parallel()
	for _, names := range [][2]string{
		{"fix-login", "fix_login"},
		{"Fix.Login", "fix_login"},
		{"task-1", "TASK-1"},
		{"task_1_fresh_test", "task_1:fresh:test"},
	} {
		a, b := names[0], names[1]
		assert.NotEqual(t, services.Database(a), services.Database(b), "%s and %s", a, b)
		assert.NotEqual(t, services.Bucket(a), services.Bucket(b), "%s and %s", a, b)
		assert.NotEqual(t, services.Account(a), services.Account(b), "%s and %s", a, b)
	}
	fresh := services.Environment{Name: "task_1", Fresh: "test"}
	assert.NotEqual(t, services.Database("task_1_fresh_test"), services.DatabaseOf(fresh), "a fresh run never takes the database of an environment")
	assert.NotEqual(t, services.DatabaseOf(services.Environment{Name: "task_1"}), services.DatabaseOf(fresh))
}

func TestTwoGroupsNeverShareATemplate(t *testing.T) {
	t.Parallel()
	template := func(repo string, sharedWith []string, scenario string) string {
		return services.Template(services.Group(repo, sharedWith), scenario)
	}
	assert.NotEqual(t, template("acme/api", nil, "default"), template("other/api", nil, "default"), "two owners")
	assert.NotEqual(t, template("acme/a-b", []string{"c"}, "default"), template("acme/a", []string{"b-c"}, "default"), "names with dashes")
	assert.NotEqual(t, template("acme/a", nil, "b-c"), template("acme/a-b", nil, "c"), "a group and its scenario")
	assert.Equal(t, template("acme/api", []string{"web"}, "default"), template("acme/web", []string{"api"}, "default"), "one group, from either of its repositories")
}

func TestContainersRestartingOverAndOverAreMadeAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := fresh()
	o, _ := options(t, c, file())
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	var clock sync.Mutex
	o.Now = func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		return now
	}
	s := services.New(o)
	_, err := s.Up(ctx, "shop")
	require.NoError(t, err)
	_, err = s.Up(ctx, "shop")
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("restarting shop"), "looked at once a minute at most")

	e := services.Environment{Name: "task_1"}
	_, err = s.Share(ctx, "shop", e, file())
	require.NoError(t, err)
	looked := c.called("datname = '" + db1 + "'")
	_, err = s.Share(ctx, "shop", e, file())
	require.NoError(t, err)
	require.Equal(t, looked, c.called("datname = '"+db1+"'"), "a database made is not looked for again")

	kept := filepath.Join(folderOf(t, s, "shop"), "data", "db", "kept")
	broken := filepath.Join(folderOf(t, s, "shop"), "data", "search", "PG_VERSION")
	for _, path := range []string{kept, broken} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("17"), 0o600))
	}
	c.set("restarting shop", "search\n")
	clock.Lock()
	now = now.Add(2 * time.Minute)
	clock.Unlock()
	_, err = s.Up(ctx, "shop")
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("renew shop search"), "made again, its anonymous volumes fresh")
	assert.NotEmpty(t, s.Generation("shop"), "a new generation of its data")
	assert.NoFileExists(t, broken, "its data in data/ goes too")
	assert.FileExists(t, kept, "never the data of another")
	_, err = s.Share(ctx, "shop", e, file())
	require.NoError(t, err)
	assert.Greater(t, c.called("datname = '"+db1+"'"), looked, "the databases made again in the fresh volumes")

	c.set("restarting shop", "../db\n")
	clock.Lock()
	now = now.Add(2 * time.Minute)
	clock.Unlock()
	_, err = s.Up(ctx, "shop")
	require.ErrorIs(t, err, services.ErrInvalidService)
	assert.FileExists(t, kept, "never out of the folder of a service")

	c.set("restarting shop", "search\n")
	c.fail("renew shop")
	clock.Lock()
	now = now.Add(2 * time.Minute)
	clock.Unlock()
	_, err = s.Up(ctx, "shop")
	require.ErrorContains(t, err, "make again search of shop")
}

func TestServicesThatDoNotComeUpAreMadeAgainOnlyWhenRestarting(t *testing.T) {
	t.Parallel()
	up := func(restarting string) (*fakeContainers, services.Services, error) {
		c := fresh()
		c.set("restarting acme", restarting)
		c.failures["up acme"] = true
		s := newServices(t, c, file())
		_, err := s.Up(t.Context(), "acme")
		return c, s, err
	}

	c, s, err := up("")
	require.ErrorContains(t, err, "failed: up acme", "only slow to come up: its data stays")
	assert.Zero(t, c.called("renew"))
	assert.Empty(t, s.Generation("acme"))

	c, s, err = up("search\n")
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("renew acme search"), "restarting over and over: made again")
	assert.NotEmpty(t, s.Generation("acme"), "what was built on its data is built again")
}

func TestASlowWorkspaceHoldsNoOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	release := make(chan struct{})
	c := fresh()
	c.hold = map[string]chan struct{}{"up slow": release}
	c.entered = make(chan string, 1)
	s := newServices(t, c, file())

	done := make(chan error, 1)
	go func() {
		_, err := s.Up(ctx, "slow")
		done <- err
	}()
	<-c.entered
	_, err := s.Share(ctx, "quick", env1, file())
	require.NoError(t, err, "another workspace comes up while one is still coming up")
	_, err = s.Address("slow", "db", 5432)
	require.NoError(t, err, "a call needing no container waits for none")

	// A second caller of the slow workspace waits for the first, and never brings it up twice.
	second := make(chan error, 1)
	go func() {
		_, err := s.Up(ctx, "slow")
		second <- err
	}()
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, <-second)
	assert.Equal(t, 1, c.called("up slow"), "brought up once")

	waiting, cancel := context.WithCancel(ctx)
	hold := make(chan struct{})
	c.mu.Lock()
	c.hold = map[string]chan struct{}{"up other": hold}
	c.mu.Unlock()
	other := make(chan error, 1)
	go func() {
		_, err := s.Up(ctx, "other")
		other <- err
	}()
	<-c.entered
	cancel()
	_, err = s.Up(waiting, "other")
	require.ErrorIs(t, err, context.Canceled, "a caller waiting may give up")
	close(hold)
	require.NoError(t, <-other)
}

func TestTwoEnvironmentsMakeTheirDatabasesAtOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	only := &colonyfile.File{Services: map[string]colonyfile.Service{"db": file().Services["db"]}}
	release := make(chan struct{})
	c := &fakeContainers{}
	c.hold = map[string]chan struct{}{`CREATE DATABASE "` + db1 + `"`: release}
	c.entered = make(chan string, 1)
	s := newServices(t, c, only)
	_, err := s.Up(ctx, "shop")
	require.NoError(t, err)

	first := make(chan error, 2)
	go func() {
		_, err := s.Share(ctx, "shop", services.Environment{Name: "task_1"}, only)
		first <- err
	}()
	<-c.entered
	_, err = s.Share(ctx, "shop", services.Environment{Name: "task_2"}, only)
	require.NoError(t, err, "the database of another environment is made while one is being made")
	go func() {
		_, err := s.Share(ctx, "shop", services.Environment{Name: "task_1"}, only)
		first <- err
	}()
	close(release)
	require.NoError(t, <-first)
	require.NoError(t, <-first)
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`"`), "the same database is made once")
}

func TestAPartMadeWhileItsContainersAreMadeAgainIsMadeAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	only := &colonyfile.File{Services: map[string]colonyfile.Service{"db": file().Services["db"]}}
	release := make(chan struct{})
	c := &fakeContainers{}
	c.hold = map[string]chan struct{}{`CREATE DATABASE "` + db1 + `"`: release}
	c.entered = make(chan string, 1)
	o, _ := options(t, c, only)
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	var clock sync.Mutex
	o.Now = func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		return now
	}
	s := services.New(o)
	_, err := s.Up(ctx, "shop")
	require.NoError(t, err)

	made := make(chan error, 1)
	go func() {
		_, err := s.Share(ctx, "shop", env1, only)
		made <- err
	}()
	<-c.entered
	c.set("restarting shop", "db\n")
	clock.Lock()
	now = now.Add(2 * time.Minute)
	clock.Unlock()
	_, err = s.Up(ctx, "shop")
	require.NoError(t, err)
	require.Equal(t, 1, c.called("renew shop db"), "its containers made again while the database was being made")
	close(release)
	require.NoError(t, <-made)

	_, err = s.Share(ctx, "shop", env1, only)
	require.NoError(t, err)
	assert.Equal(t, 2, c.called("datname = '"+db1+"'"), "made in the containers before: looked for again")
}

func TestALeftoverThatCannotBeGivenBackIsGivenBackAgainNextTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	only := &colonyfile.File{Services: map[string]colonyfile.Service{"db": file().Services["db"]}}
	// A database of a task_1 gone, whose record is gone with it, which cannot be dropped at first.
	pg := &cluster{databases: map[string]bool{db1: true}}
	c := &fakeContainers{answer: pg.answer, failures: map[string]bool{"DROP DATABASE": true}}
	o, r := options(t, c, only)
	s := services.New(o)
	_, err := s.Share(ctx, "shop", env1, only)
	require.ErrorContains(t, err, "give back what "+db1+" holds before task_1 takes it")
	assert.Empty(t, r.held(), "not kept: the leftover is not the environment's")
	assert.Zero(t, c.called("CREATE DATABASE"))

	c.mu.Lock()
	c.failures = nil
	c.mu.Unlock()
	_, err = s.Share(ctx, "shop", env1, only)
	require.NoError(t, err)
	assert.Equal(t, 2, c.called(`DROP DATABASE IF EXISTS "`+db1+`"`), "the retry gives it back again, never takes it up")
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`"`), "then its own made")
	assert.Equal(t, []services.Part{{Service: "db", Type: "postgres", Name: db1}}, r.held())
}

func TestAPartGivenBackWhileItIsMadeIsMadeAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	only := &colonyfile.File{Services: map[string]colonyfile.Service{"db": file().Services["db"]}}
	release := make(chan struct{})
	c := &fakeContainers{}
	c.hold = map[string]chan struct{}{`CREATE DATABASE "` + db1 + `"`: release}
	c.entered = make(chan string, 1)
	s := newServices(t, c, only)
	_, err := s.Up(ctx, "shop")
	require.NoError(t, err)

	made := make(chan error, 1)
	go func() {
		_, err := s.Share(ctx, "shop", env1, only)
		made <- err
	}()
	<-c.entered
	require.NoError(t, s.Release(ctx, "shop", []services.Part{{Service: "db", Type: "postgres", Name: db1}}))
	close(release)
	require.NoError(t, <-made)

	_, err = s.Share(ctx, "shop", env1, only)
	require.NoError(t, err)
	assert.Equal(t, 2, c.called("datname = '"+db1+"'"), "given back while it was made: looked for again")
}

func TestAContainerIsMadeAgainOnlyOnceSeenRestartingAtEveryLook(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	looks := func(seen ...string) *fakeContainers {
		c := fresh()
		c.failures["up shop"] = true
		var mu sync.Mutex
		c.answer = func(line string) (string, bool, error) {
			if !strings.HasPrefix(line, "restarting shop") {
				return "", false, nil
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) == 0 {
				return "", true, nil
			}
			out := seen[0]
			seen = seen[1:]
			return out, true, nil
		}
		return c
	}

	c := looks("search", "", "search")
	_, err := newServices(t, c, file()).Up(ctx, "shop")
	require.ErrorContains(t, err, "failed: up shop", "restarted once: its data stays")
	assert.Equal(t, 2, c.called("restarting shop"), "no need to look again once it stopped restarting")
	assert.Zero(t, c.called("renew"))

	c = looks("search db", "db search", "db")
	_, err = newServices(t, c, file()).Up(ctx, "shop")
	require.NoError(t, err)
	assert.Equal(t, 3, c.called("restarting shop"))
	assert.Equal(t, 1, c.called("renew shop db"), "the one seen at every look alone")
	assert.Zero(t, c.called("renew shop search"))

	c = looks("search", "search")
	c.failures["restarting shop"] = true
	_, err = newServices(t, c, file()).Up(ctx, "shop")
	require.ErrorContains(t, err, "failed: up shop", "a look that fails changes nothing")

	c = looks("search")
	o, _ := options(t, c, file())
	o.SampleEvery = time.Hour
	waiting, cancel := context.WithCancel(ctx)
	cancel()
	_, err = services.New(o).Up(waiting, "shop")
	require.Error(t, err, "given up while it waited to look again")
	assert.Zero(t, c.called("renew"))
}

func TestAServiceNamedOutOfItsWorkspaceIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, name := range []string{"../x", "a/b", "..", "Db", "x/../../y"} {
		escaping := &colonyfile.File{Services: map[string]colonyfile.Service{
			name: {Type: "nats", Image: "nats:2.12.1-alpine", Memory: 256 << 20},
		}}
		c := &fakeContainers{}
		o, _ := options(t, c, escaping)
		s := services.New(o)
		_, err := s.Up(ctx, "shop")
		require.ErrorIs(t, err, services.ErrInvalidService, name)
		assert.Zero(t, c.called("up shop"), "never brought up: %s", name)
		entries, err := os.ReadDir(o.Paths.Root)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "nothing written beside the workspaces: %s", name)

		err = s.Release(ctx, "shop", []services.Part{{Service: name, Type: "nats", Name: account1}})
		require.ErrorIs(t, err, services.ErrInvalidService, "the services of a workspace naming one are refused whole: %s", name)
	}

	// A record naming such a service gives back nothing of it: the workspace runs none.
	o, r := options(t, &fakeContainers{}, natsOnly())
	s := services.New(o)
	_, err := s.Share(ctx, "core", services.Environment{Name: "task_1"}, natsOnly())
	require.NoError(t, err)
	require.NoError(t, s.Release(ctx, "core", append(r.held(), services.Part{Service: "../bus", Type: "nats", Name: account1})))
	entries, err := os.ReadDir(o.Paths.Root)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "nothing written beside the workspaces")
}
