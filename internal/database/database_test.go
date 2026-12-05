package database_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// fakeData records what the databases ask of the services, as lines ("migrate t_… 0001-a.sql").
type fakeData struct {
	mu         sync.Mutex
	calls      []string
	accounts   int
	fail       string
	folder     string
	generation string
	// hang holds every drop until its context ends.
	hang bool
}

func (d *fakeData) note(call string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, call)
	if d.fail != "" && strings.HasPrefix(call, d.fail) {
		return errors.New("failed: " + call)
	}
	return nil
}

func (d *fakeData) has(prefix string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (d *fakeData) set(fail, generation string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fail, d.generation = fail, generation
}

func (d *fakeData) Up(context.Context, string) (map[string]services.Declared, error) {
	return nil, d.note("up")
}

func (d *fakeData) Share(_ context.Context, _ string, e services.Environment, _ *colonyfile.File) (services.Share, error) {
	return services.Share{}, d.note("share " + services.DatabaseOf(e))
}

func (d *fakeData) RunSQL(_ context.Context, _, _, db string, files []string, record bool) error {
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	kind := "seed"
	if record {
		kind = "migrate"
	}
	return d.note(kind + " " + db + " " + strings.Join(names, ","))
}

func (d *fakeData) Promote(_ context.Context, _, _, next, template string) error {
	return d.note("promote " + next + " " + template)
}

func (d *fakeData) DropDatabase(ctx context.Context, _, _, db string) error {
	d.mu.Lock()
	hang := d.hang
	d.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return d.note("drop " + db)
}

func (d *fakeData) Catalog(_ context.Context, _, _, db, kind string) ([]services.Entry, error) {
	if err := d.note("catalog " + db + " " + kind); err != nil {
		return nil, err
	}
	var entries []services.Entry
	for range d.accounts {
		entries = append(entries, services.Entry{Kind: "account", Name: "reader", Data: []byte(`{"email":"reader@example.test"}`)})
	}
	return entries, nil
}

// Query answers with the database it read; a statement that writes is refused, as the read-only
// transaction of services.ReadOnlyQuery does.
func (d *fakeData) Query(_ context.Context, workspace, service, db, statement string) (string, error) {
	if err := d.note("query " + workspace + " " + service + " " + db + " " + statement); err != nil {
		return "", err
	}
	if strings.HasPrefix(statement, "delete") {
		return "", fmt.Errorf("%w: cannot execute DELETE in a read-only transaction", services.ErrStatementFailed)
	}
	return "rows of " + db + "\n", nil
}

func (d *fakeData) Snapshot(_ context.Context, _ string, e services.Environment, _, name string) error {
	return d.note("snapshot " + services.Database(e.Name) + " " + name)
}

func (d *fakeData) Restore(_ context.Context, _ string, e services.Environment, _, name string) error {
	return d.note("restore " + services.Database(e.Name) + " " + name)
}

func (d *fakeData) Folder(string) (string, error) {
	if d.folder == "" {
		return "", errors.New("no folder")
	}
	return d.folder, nil
}

func (d *fakeData) Generation(string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.generation
}

// fakeRunner runs the jobs that are commands, ending each with the exit code of its name.
type fakeRunner struct {
	mu    sync.Mutex
	jobs  []database.Job
	exits map[string]int
	err   error
	// started receives each job, and release, when set, holds it until closed.
	started chan database.Job
	release chan struct{}
}

func (r *fakeRunner) Run(_ context.Context, job database.Job) (database.Result, error) {
	r.mu.Lock()
	r.jobs = append(r.jobs, job)
	started, release, exit, err := r.started, r.release, r.exits[job.Name], r.err
	r.mu.Unlock()
	if started != nil {
		started <- job
	}
	if release != nil {
		<-release
	}
	return database.Result{ExitCode: exit, Log: "logs/" + job.Env.Name + "/" + job.Name + ".log"}, err
}

func (r *fakeRunner) ran(name string) []database.Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	var jobs []database.Job
	for _, j := range r.jobs {
		if j.Name == name {
			jobs = append(jobs, j)
		}
	}
	return jobs
}

// The manager of the environments keeps what the databases change on their records.
var _ database.Records = (*env.Manager)(nil)

// fakeRecords keeps what the databases change on the records.
type fakeRecords struct {
	mu        sync.Mutex
	migrated  map[string]string
	scenarios map[string]string
	err       error
}

func (r *fakeRecords) MarkMigrated(env, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if r.migrated == nil {
		r.migrated = map[string]string{}
	}
	r.migrated[env] = key
	return nil
}

func (r *fakeRecords) SetData(env, scenario string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if r.scenarios == nil {
		r.scenarios = map[string]string{}
	}
	r.scenarios[env] = scenario
	return nil
}

func (r *fakeRecords) key(env string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.migrated[env]
}

const withData = `version: 1
services:
  db: { type: postgres, image: postgres:18.1-alpine, memory: 1g }
database:
  service: db
  migrate: { sql: [db/migrations/*.sql] }
  seed:
    default: { sql: [db/seed/*.sql] }
    empty: { sql: [] }
    heavy: { run: "pnpm exec seed heavy" }
  rebuild_when: [db/**]
commands:
  test: { run: echo test, cpu: 1, memory: 1g }
  check: [test]
`

// fixture is a worktree holding a colony.yaml, its migrations and its seed, and the databases of
// the tests on fakes.
type fixture struct {
	dir     string
	file    *colonyfile.File
	data    *fakeData
	runner  *fakeRunner
	records *fakeRecords
	db      database.Database
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func newFixture(t *testing.T, content string) *fixture {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, colonyfile.FileName, content)
	write(t, dir, "db/migrations/0002-b.sql", "b")
	write(t, dir, "db/migrations/0001-a.sql", "a")
	write(t, dir, "db/seed/0001-reader.sql", "reader")
	f, err := colonyfile.Parse([]byte(content))
	require.NoError(t, err)
	fx := &fixture{
		dir: dir, file: f,
		data:    &fakeData{accounts: 1, folder: t.TempDir()},
		runner:  &fakeRunner{},
		records: &fakeRecords{},
	}
	fx.db = database.New(database.Options{Data: fx.data, Runner: fx.runner, Records: fx.records, Log: zerolog.Nop()})
	return fx
}

// env is the environment name of the fixture, its worktree the folder of the fixture.
func (fx *fixture) env(name string) database.Environment {
	return database.Environment{
		Environment: services.Environment{Name: name, Repo: "acme/api"},
		Workspace:   "core",
		Dir:         fx.dir,
		Migrated:    fx.records.key(name),
	}
}

var (
	db1  = services.Database("task_1")
	next = func(scenario string) string {
		return services.Database(services.TemplateRecord("acme/api", scenario) + ":next")
	}
	template = func(scenario string) string { return services.Template("acme/api", scenario) }
)

func TestTemplatesAreBuiltOnBaseAndOnlyAgainWhenTheirFilesChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 1, fx.data.has("migrate "+next("default")+" 0001-a.sql,0002-b.sql"), "the migrations in the order of their names")
	assert.Equal(t, 1, fx.data.has("seed "+next("default")+" 0001-reader.sql"))
	assert.Equal(t, 1, fx.data.has("promote "+next("default")+" "+template("default")))
	assert.Equal(t, 1, fx.data.has("promote "+next("empty")+" "+template("empty")))
	assert.Equal(t, 1, fx.data.has("promote "+next("heavy")+" "+template("heavy")), "a seed that is a command")
	assert.Equal(t, 0, fx.data.has("catalog "+next("empty")), "an empty scenario needs no account")
	heavy := fx.runner.ran(database.SeedPrefix + "heavy")
	require.Len(t, heavy, 1)
	assert.Equal(t, "pnpm exec seed heavy", heavy[0].Command.Run)
	assert.True(t, heavy[0].Low, "at the priority of base/")
	assert.Equal(t, next("heavy"), services.DatabaseOf(heavy[0].Env.Environment))

	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 3, fx.data.has("promote"), "unchanged files: no build")

	write(t, fx.dir, "db/migrations/0003-c.sql", "c")
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 6, fx.data.has("promote"))

	fx.data.set("", "g2")
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 9, fx.data.has("promote"), "the databases made again: built again")
}

func TestTemplatesAreBuiltAgainWhenTheirSectionChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	require.Equal(t, 3, fx.data.has("promote"))

	write(t, fx.dir, colonyfile.FileName, strings.Replace(withData, "    empty: { sql: [] }\n", "    empty: { sql: [] }\n    admin: { sql: [] }\n", 1))
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))

	assert.Equal(t, 7, fx.data.has("promote"), "a scenario added, its files the same: built again")
	assert.Equal(t, 1, fx.data.has("promote "+next("admin")+" "+template("admin")))
}

func TestTheTemplatesOfAGroupAreBuiltOneAfterTheOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	fx.runner.started, fx.runner.release = make(chan database.Job, 4), make(chan struct{})
	first := make(chan error, 1)
	go func() { first <- fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir) }()
	<-fx.runner.started

	given, giveUp := context.WithCancel(ctx)
	giveUp()
	err := fx.db.BuildTemplates(given, "acme/api", "core", fx.dir)
	require.ErrorIs(t, err, context.Canceled, "it waits for the build going on")

	close(fx.runner.release)
	require.NoError(t, <-first)
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 3, fx.data.has("promote"), "the one after finds them built")
}

func TestAPassWithNothingToBuildBringsNoServiceUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	require.Equal(t, 1, fx.data.has("up"))

	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 1, fx.data.has("up"), "the same files and generation: no container started")

	fx.data.set("", "g2")
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 2, fx.data.has("up"), "a new generation, seen without starting them: built again")
	assert.Equal(t, 6, fx.data.has("promote"))
}

func TestAFailedBuildIsTriedAgainOnceItsKeyChangesOrAnHourLater(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	later := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
	fx.db = database.New(database.Options{Data: fx.data, Runner: fx.runner, Records: fx.records, Log: zerolog.Nop(), Now: clock})
	fx.data.set("up", "")
	require.ErrorContains(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), "failed: up", "no engine of containers")

	later(database.RetryTemplatesAfter - time.Minute)
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), "the same key: not tried again")
	assert.Equal(t, 1, fx.data.has("up"), "nor the engine")
	later(time.Minute)
	require.ErrorContains(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), "failed: up", "an hour later")
	assert.Equal(t, 2, fx.data.has("up"))

	fx.data.set("", "")
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Zero(t, fx.data.has("promote"), "still the key that failed")
	write(t, fx.dir, "db/migrations/0003-c.sql", "c")
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 3, fx.data.has("promote"), "its files changed: built")

	fx.data.set("seed", "")
	write(t, fx.dir, "db/migrations/0004-d.sql", "d")
	require.Error(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	fx.data.set("", "")
	later(database.RetryTemplatesAfter)
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	assert.Equal(t, 6, fx.data.has("promote"), "built once tried again, then kept")
}

func TestRepositoriesSharingADatabaseBuildItsTemplatesWhenTheirOwnFilesChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, strings.Replace(withData, "  service: db\n", "  service: db\n  shared_with: [feed]\n", 1))
	feed := t.TempDir()
	write(t, feed, colonyfile.FileName, strings.Replace(withData, "  service: db\n", "  service: db\n  shared_with: [api]\n", 1))
	write(t, feed, "db/migrations/0001-feed.sql", "feed")
	write(t, feed, "db/seed/0001-reader.sql", "reader")

	for range 3 {
		require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
		require.NoError(t, fx.db.BuildTemplates(ctx, "acme/feed", "core", feed))
	}

	assert.Equal(t, 6, fx.data.has("promote"), "each built them once, never again because the other did")
	write(t, feed, "db/migrations/0002-more.sql", "more")
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir))
	require.NoError(t, fx.db.BuildTemplates(ctx, "acme/feed", "core", feed))
	assert.Equal(t, 9, fx.data.has("promote"), "the one whose files changed")
}

func TestATemplateWithoutAccountIsNotPromoted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	fx.data.accounts = 0
	err := fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir)
	require.ErrorIs(t, err, services.ErrNoAccount)
	assert.Equal(t, 0, fx.data.has("promote "+next("default")))

	for _, failing := range []string{"up", "drop", "migrate", "seed", "catalog", "promote", "share"} {
		fx := newFixture(t, withData)
		fx.data.fail = failing
		require.Error(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), failing)
	}

	fx = newFixture(t, withData)
	fx.runner.exits = map[string]int{database.SeedPrefix + "heavy": 3}
	err = fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir)
	require.ErrorIs(t, err, database.ErrSeed)
	require.ErrorContains(t, err, "see logs/")

	fx = newFixture(t, withData)
	fx.runner.err = errors.New("queue gone")
	require.ErrorContains(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), "queue gone")
}

func TestTemplatesOfARepositoryWithoutDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := database.New(database.Options{Data: &fakeData{}})
	require.NoError(t, db.BuildTemplates(ctx, "acme/api", "core", t.TempDir()), "no colony.yaml")
	dir := t.TempDir()
	write(t, dir, colonyfile.FileName, "version: 1\ncommands: { check: [test], test: { run: x, cpu: 1, memory: 1g } }\n")
	require.NoError(t, db.BuildTemplates(ctx, "acme/api", "core", dir), "no database")
	write(t, dir, colonyfile.FileName, "version: [")
	require.ErrorIs(t, db.BuildTemplates(ctx, "acme/api", "core", dir), colonyfile.ErrInvalidFile)
}

func TestTemplatesWhoseKeyCannotBeKept(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	fx.data.folder = blocked
	require.ErrorContains(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), "template key")

	fx = newFixture(t, withData)
	fx.data.folder = ""
	require.ErrorContains(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), "no folder")

	fx = newFixture(t, withData)
	require.NoError(t, os.Mkdir(filepath.Join(fx.data.folder, "templates"), 0o750))
	require.NoError(t, os.Chmod(filepath.Join(fx.data.folder, "templates"), 0o500))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(fx.data.folder, "templates"), 0o750) })
	require.ErrorContains(t, fx.db.BuildTemplates(ctx, "acme/api", "core", fx.dir), "template key")
}

func TestAnEnvironmentIsMigratedWhenItsMigrationsChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	require.NoError(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false))
	assert.Equal(t, 1, fx.data.has("migrate "+db1+" 0001-a.sql,0002-b.sql"))
	assert.Equal(t, 1, fx.data.has("share "+db1), "its database made before it is migrated")
	assert.NotEmpty(t, fx.records.key("task_1"), "its record keeps the key")

	require.NoError(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false))
	assert.Equal(t, 1, fx.data.has("migrate "+db1), "nothing changed")
	// task_1 removed, and a new task_1 made: its record is new, its database too.
	again := fx.env("task_1")
	again.Migrated = ""
	require.NoError(t, fx.db.Migrate(ctx, again, fx.file, io.Discard, false))
	assert.Equal(t, 2, fx.data.has("migrate "+db1), "a new environment of the same name is migrated, whatever an earlier one was")

	fx.data.set("", "g2")
	require.NoError(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false))
	assert.Equal(t, 3, fx.data.has("migrate "+db1+" 0001-a.sql,0002-b.sql"), "its database made again: migrated again")
	write(t, fx.dir, "db/migrations/0003-c.sql", "c")
	require.NoError(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false))
	assert.Equal(t, 1, fx.data.has("migrate "+db1+" 0001-a.sql,0002-b.sql,0003-c.sql"))

	fx.data.set("migrate", "g2")
	write(t, fx.dir, "db/migrations/0004-d.sql", "d")
	require.ErrorContains(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false), "failed: migrate")

	fx = newFixture(t, withData)
	fx.records.err = errors.New("registry down")
	require.ErrorContains(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false), "registry down")
	fx = newFixture(t, withData)
	fx.data.fail = "up"
	require.Error(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false))
	write(t, fx.dir, "db/broken", "")
	require.NoError(t, os.Chmod(filepath.Join(fx.dir, "db", "broken"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(fx.dir, "db", "broken"), 0o600) })
	fx.data.fail = ""
	require.ErrorContains(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, false), "key db/broken")

	none := &colonyfile.File{}
	require.NoError(t, fx.db.Migrate(ctx, fx.env("task_1"), none, io.Discard, true), "no database, nothing to migrate")
}

func TestAMigrationThatIsACommand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, strings.Replace(withData, "migrate: { sql: [db/migrations/*.sql] }", `migrate: { run: "pnpm exec migrate" }`, 1))
	require.NoError(t, fx.db.Migrate(ctx, fx.env("task_1"), fx.file, io.Discard, true))
	jobs := fx.runner.ran(database.MigrateCommand)
	require.Len(t, jobs, 1)
	assert.Equal(t, "pnpm exec migrate", jobs[0].Command.Run)
	assert.True(t, jobs[0].Keep, "asked for: what it writes in the tracked files stays")
	assert.InDelta(t, 1.0, jobs[0].Command.CPU, 0)

	require.NoError(t, fx.db.Migrate(ctx, fx.env("task_2"), fx.file, io.Discard, false))
	assert.False(t, fx.runner.ran(database.MigrateCommand)[1].Keep, "on its own: put back")
}

func TestTwoCommandsOfAnEnvironmentWaitForTheSameMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, strings.Replace(withData, "migrate: { sql: [db/migrations/*.sql] }", `migrate: { run: "pnpm exec migrate" }`, 1))
	fx.runner.started = make(chan database.Job, 2)
	fx.runner.release = make(chan struct{})

	waiting := make(chan string, 2)
	database.OnWait(fx.db, func(env string) { waiting <- env })

	done := make(chan error, 2)
	first, second := fx.env("task_1"), fx.env("task_1")
	go func() { done <- fx.db.Migrate(ctx, first, fx.file, io.Discard, false) }()
	<-fx.runner.started
	go func() { done <- fx.db.Migrate(ctx, second, fx.file, io.Discard, false) }()
	assert.Equal(t, "task_1", <-waiting)
	close(fx.runner.release)
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	assert.Len(t, fx.runner.ran(database.MigrateCommand), 1, "one migration, which both waited for")

	cancelled, cancel := context.WithCancel(ctx)
	fx.runner.mu.Lock()
	fx.runner.release = make(chan struct{})
	fx.runner.mu.Unlock()
	go func() { done <- fx.db.Migrate(ctx, fx.env("task_2"), fx.file, io.Discard, true) }()
	<-fx.runner.started
	cancel()
	require.ErrorIs(t, fx.db.Migrate(cancelled, fx.env("task_2"), fx.file, io.Discard, true), context.Canceled, "a caller waiting may give up")
	close(fx.runner.release)
	require.NoError(t, <-done)
}

func TestDatabaseActions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	do := func(action, arg string) (string, error) {
		return fx.db.Do(ctx, fx.env("task_1"), fx.file, action, arg, io.Discard)
	}

	out, err := do("migrate", "")
	require.NoError(t, err)
	assert.Equal(t, "migrated "+db1+"\n", out)
	out, err = do("reset", "empty")
	require.NoError(t, err)
	assert.Equal(t, db1+" copied again from the template empty\n", out)
	assert.Equal(t, 1, fx.data.has("drop "+db1))
	assert.Equal(t, "empty", fx.records.scenarios["task_1"])
	assert.Equal(t, 2, fx.data.has("migrate "+db1+" 0001-a.sql,0002-b.sql"), "migrated again on its copy")
	_, err = do("reset", "")
	require.NoError(t, err, "its own scenario")
	_, err = do("reset", "nope")
	require.ErrorIs(t, err, database.ErrInvalidArgument)
	require.ErrorContains(t, err, "no scenario")

	out, err = do("snapshot", "before")
	require.NoError(t, err)
	assert.Equal(t, "snapshot before kept\n", out)
	assert.Equal(t, 1, fx.data.has("snapshot "+db1+" before"))
	out, err = do("restore", "before")
	require.NoError(t, err)
	assert.Equal(t, "restored before\n", out)
	for _, name := range []string{"Bad-Name", strings.Repeat("a", 41), ""} {
		_, err = do("snapshot", name)
		require.ErrorIs(t, err, database.ErrInvalidArgument, name)
	}
	out, err = do("data", "account")
	require.NoError(t, err)
	assert.Contains(t, out, `"name":"reader"`)
	_, err = do("drop", "")
	require.ErrorContains(t, err, "colony db drop")

	for _, failing := range []struct{ fail, action, arg string }{
		{"catalog", "data", ""},
		{"share", "data", ""},
		{"drop", "reset", ""},
		{"migrate", "migrate", ""},
		{"share", "snapshot", "x"},
		{"share", "sql", "select 1"},
		{"share", "reset", ""},
	} {
		fx.data.set(failing.fail, "")
		_, err = do(failing.action, failing.arg)
		require.ErrorContains(t, err, "failed: "+failing.fail, failing)
	}
	fx.data.set("", "")
	fx.records.err = errors.New("registry down")
	_, err = do("reset", "")
	require.ErrorContains(t, err, "registry down")
}

func TestSQLReadsTheDatabaseOfItsOwnEnvironmentAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	const count = "select count(*) from parcels"
	out, err := fx.db.Do(ctx, fx.env("task_1"), fx.file, "sql", count, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "rows of "+db1+"\n", out)
	out, err = fx.db.Do(ctx, fx.env("task_2"), fx.file, "sql", count, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "rows of "+services.Database("task_2")+"\n", out)
	assert.Equal(t, 1, fx.data.has("query core db "+db1+" "+count))
	assert.Equal(t, 2, fx.data.has("query"), "never the database of the other")

	_, err = fx.db.Do(ctx, fx.env("task_1"), fx.file, "sql", "delete from parcels", io.Discard)
	require.ErrorIs(t, err, services.ErrStatementFailed)
	assert.Equal(t, cli.ExitFailed, database.Code(err), "a statement refused fails, as a test does")
	_, err = fx.db.Do(ctx, fx.env("task_1"), fx.file, "sql", "  ", io.Discard)
	assert.Equal(t, cli.ExitRefused, database.Code(err), "no statement")
	assert.Equal(t, 3, fx.data.has("query"))
}

func TestDatabaseActionsWithoutDatabase(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, withData)
	_, err := fx.db.Do(t.Context(), fx.env("task_1"), &colonyfile.File{}, "migrate", "", io.Discard)
	require.ErrorIs(t, err, database.ErrNoDatabase)
	assert.Equal(t, cli.ExitRefused, database.Code(err))
}

func TestAFreshCommandRunsOnADatabaseOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, withData)
	fresh, end, err := fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.NoError(t, err)
	db := services.DatabaseOf(fresh.Environment)
	assert.Equal(t, "test:e2e", fresh.Fresh)
	assert.NotEqual(t, db1, db)
	assert.Equal(t, 1, fx.data.has("drop "+db), "one a run cut short left")
	assert.Equal(t, 1, fx.data.has("migrate "+db+" 0001-a.sql,0002-b.sql"), "migrated to its worktree")
	end()
	assert.Equal(t, 2, fx.data.has("drop "+db), "dropped once the run ends")
	assert.Zero(t, fx.data.has("drop "+db1), "the database of the environment stays")

	fx.data.set("migrate", "")
	_, _, err = fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.ErrorContains(t, err, "failed: migrate")
	assert.Equal(t, 4, fx.data.has("drop "+db), "dropped after a failed migration too")

	fx.data.set("drop", "")
	_, _, err = fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.ErrorContains(t, err, "failed: drop")

	fx = newFixture(t, withData)
	_, end, err = fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.NoError(t, err)
	fx.data.set("drop", "")
	end()

	// The end of a run never waits for ever on a drop that hangs.
	fx = newFixture(t, withData)
	fx.db = database.New(database.Options{Data: fx.data, Runner: fx.runner, Records: fx.records, Log: zerolog.Nop(), EndWithin: time.Millisecond})
	_, end, err = fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.NoError(t, err)
	fx.data.mu.Lock()
	fx.data.hang = true
	fx.data.mu.Unlock()
	end()

	same, end, err := fx.db.Fresh(ctx, fx.env("task_1"), &colonyfile.File{}, "test:e2e", io.Discard)
	require.NoError(t, err)
	end()
	assert.Empty(t, same.Fresh, "no database: the run reaches that of nothing")
}

func TestTheCommandsOfTheSteps(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte(withData))
	require.NoError(t, err)
	c, ok := database.StepCommand(f, database.SeedPrefix+"heavy")
	require.True(t, ok)
	assert.Equal(t, "pnpm exec seed heavy", c.Run)
	_, ok = database.StepCommand(f, database.MigrateCommand)
	assert.False(t, ok, "SQL files: no command")
	_, ok = database.StepCommand(f, "test")
	assert.False(t, ok)
	_, ok = database.StepCommand(&colonyfile.File{}, database.MigrateCommand)
	assert.False(t, ok)

	f.Database.Migrate = colonyfile.Step{Run: "pnpm exec migrate"}
	for _, name := range []string{database.MigrateCommand, database.FreshMigratePrefix + "test:e2e"} {
		c, ok = database.StepCommand(f, name)
		require.True(t, ok, name)
		assert.Equal(t, "pnpm exec migrate", c.Run, "the migration of a fresh run is the one of its environment")
	}
}

func TestTwoRunsOfAFreshCommandTakeTurns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newFixture(t, strings.Replace(withData, "migrate: { sql: [db/migrations/*.sql] }", `migrate: { run: "pnpm exec migrate" }`, 1))
	db := services.DatabaseOf(services.Environment{Name: "task_1", Fresh: "test:e2e"})
	_, endFirst, err := fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.NoError(t, err)
	migrations := fx.runner.ran(database.FreshMigratePrefix + "test:e2e")
	require.Len(t, migrations, 1, "named after its command, apart from the migration of its environment")
	assert.Equal(t, "pnpm exec migrate", migrations[0].Command.Run)

	given, giveUp := context.WithCancel(ctx)
	giveUp()
	_, _, err = fx.db.Fresh(given, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.ErrorIs(t, err, context.Canceled, "the next run of the command waits for the end of the first")
	assert.Equal(t, 1, fx.data.has("drop "+db), "and drops nothing of it meanwhile")
	_, endOther, err := fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "e2e:api", io.Discard)
	require.NoError(t, err, "another command has its own")
	endOther()

	endFirst()
	assert.Equal(t, 2, fx.data.has("drop "+db))
	_, endNext, err := fx.db.Fresh(ctx, fx.env("task_1"), fx.file, "test:e2e", io.Discard)
	require.NoError(t, err, "its turn once the first dropped its copy")
	endNext()
	endNext()
	assert.Equal(t, 4, fx.data.has("drop "+db), "one drop at its end, however often it is told")
}

func TestTheExitCodeOfAnError(t *testing.T) {
	t.Parallel()
	for err, code := range map[error]int{
		nil:                                         0,
		database.ErrInvalidArgument:                 cli.ExitRefused,
		database.ErrNoDatabase:                      cli.ExitRefused,
		services.ErrChangedMigration:                cli.ExitRefused,
		services.ErrNoSnapshot:                      cli.ExitRefused,
		services.ErrStatementFailed:                 cli.ExitFailed,
		database.ErrSeed:                            cli.ExitFailed,
		services.ErrNoAccount:                       cli.ExitFailed,
		context.DeadlineExceeded:                    cli.ExitGaveUp,
		errors.New("the engine is down"):            cli.ExitMachine,
		fmt.Errorf("wrapped: %w", database.ErrSeed): cli.ExitFailed,
	} {
		assert.Equal(t, code, database.Code(err), "%v", err)
	}
}
