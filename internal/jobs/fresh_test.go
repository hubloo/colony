package jobs_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	dbmocks "github.com/hubloo/colony/internal/database/mocks"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/services"
	servicesmocks "github.com/hubloo/colony/internal/services/mocks"
	"github.com/hubloo/colony/internal/vars"
)

// freshFile migrates and seeds its database with commands that say the database they reach, and
// runs an e2e suite on a database of its own, its API started on it.
const freshFile = `version: 1
ports: [http]
services:
  db: { type: postgres, image: postgres:18.1-alpine, memory: 1g }
env:
  DATABASE_URL: ${services.db.url}
database:
  service: db
  migrate: { run: "echo migrating $COLONY_ENV on $DATABASE_URL" }
  seed:
    default: { run: "echo seeding on $DATABASE_URL" }
processes:
  api: { run: 'echo "api on $DATABASE_URL"; exec sleep 30', ready: 'log "api on"', start: manual, cpu: 1, memory: 256m }
commands:
  test: { run: "echo testing on $DATABASE_URL", cpu: 1, memory: 1g }
  test:e2e: { run: "echo e2e on $DATABASE_URL", database: fresh, processes: [api], cpu: 1, memory: 1g }
  check: [test, test:e2e]
`

// urlOf is the address of a database of the services of the tests.
func urlOf(db string) string { return "postgres://127.0.0.1:30000/" + db }

// postgres is the services of a workspace as the databases see them: each database is reached at
// urlOf, and what is dropped and promoted is noted, and each database reached or dropped, in order.
type postgres struct {
	*servicesmocks.Services

	mu       sync.Mutex
	dropped  []string
	promoted []string
	events   []string
}

func newPostgres(t *testing.T) *postgres {
	t.Helper()
	p := &postgres{Services: servicesmocks.NewServices(t)}
	p.EXPECT().Up(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	p.EXPECT().Generation(mock.Anything).Return("").Maybe()
	p.EXPECT().Folder(mock.Anything).Return(t.TempDir(), nil).Maybe()
	p.EXPECT().Share(mock.Anything, "default", mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, e services.Environment, _ *colonyfile.File) (services.Share, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.events = append(p.events, "reach "+services.DatabaseOf(e))
			return services.Share{Values: vars.Values{"services.db.url": urlOf(services.DatabaseOf(e))}}, nil
		}).Maybe()
	p.EXPECT().DropDatabase(mock.Anything, "default", "db", mock.Anything).
		RunAndReturn(func(_ context.Context, _, _, db string) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.dropped = append(p.dropped, db)
			p.events = append(p.events, "drop "+db)
			return nil
		}).Maybe()
	p.EXPECT().Catalog(mock.Anything, "default", "db", mock.Anything, "account").
		Return([]services.Entry{{Kind: "account", Name: "reader"}}, nil).Maybe()
	p.EXPECT().Promote(mock.Anything, "default", "db", mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _, _, next, template string) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.promoted = append(p.promoted, next+" "+template)
			return nil
		}).Maybe()
	return p
}

// of are the events of a database, each without its name.
func (p *postgres) of(db string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var events []string
	for _, e := range p.events {
		if what, ok := strings.CutSuffix(e, " "+db); ok {
			events = append(events, what)
		}
	}
	return events
}

func (p *postgres) drops(db string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, d := range p.dropped {
		if d == db {
			n++
		}
	}
	return n
}

// withFreshDatabases are the jobs of the stack s, its databases on pg, its processes run, as the
// service plugs them.
func withFreshDatabases(t *testing.T, s *stack, pg *postgres) (*jobs.Jobs, database.Database) {
	t.Helper()
	dbs := database.New(database.Options{
		Data: pg, Runner: jobs.DatabaseRunner{Runner: s.runner, Registry: s.envs.Registry}, Records: s.envs, Log: zerolog.Nop(),
	})
	_, sup := withProcesses(t, s)
	s.runner.Values = jobs.Values(s.envs, nil, pg, nil)
	s.runner.Fresh = jobs.Fresh(s.envs.Registry, dbs, sup)
	return jobs.New(jobs.Options{
		Envs: s.envs, Registry: s.envs.Registry, Runner: s.runner, Paths: s.paths, Queue: s.queue, Databases: dbs, Processes: sup, Log: zerolog.Nop(),
	}), dbs
}

func TestAFreshCommandRunsOnACopyMigratedToItsWorktreeThenDropped(t *testing.T) {
	t.Parallel()
	s := newStack(t, freshFile, nil)
	dir := s.env(t, "task_1")
	pg := newPostgres(t)
	j, _ := withFreshDatabases(t, s, pg)
	own := services.Database("task_1")
	fresh := services.DatabaseOf(services.Environment{Name: "task_1", Fresh: "test:e2e"})

	job, err := j.Run(jobs.Request{Folder: dir, Command: "test:e2e"})
	require.NoError(t, err)
	f := follow(t, job, 60*time.Second)

	require.NoError(t, f.end.Err, f.out)
	assert.Equal(t, "migrating task_1 on "+urlOf(own)+"\n"+
		"migrating task_1 on "+urlOf(fresh)+"\n"+
		"e2e on "+urlOf(fresh)+"\n", f.out, "the environment migrated, then the copy of the run, which the run reaches")
	assert.Equal(t, 2, pg.drops(fresh), "one a run cut short left, then the copy of the run once it ended")
	logs := filepath.Join(s.paths.Root, "repos", "acme", "api", "logs", "task_1")
	assert.Equal(t, "migrating task_1 on "+urlOf(fresh)+"\n", contentOf(t, filepath.Join(logs, "colony-migrate-fresh-test-e2e.log")),
		"its migration apart from the environment's")
	assert.Equal(t, "migrating task_1 on "+urlOf(own)+"\n", contentOf(t, filepath.Join(logs, "colony-migrate.log")))
	assert.Zero(t, pg.drops(own), "the database of the environment stays")
	assert.Equal(t, "api on "+urlOf(fresh)+"\n", contentOf(t, filepath.Join(logs, "api.log")), "its API ran on the copy")
	assert.Equal(t, proc.Stopped, processState(t, j, dir, "api"), "and stopped with the run: it did not run before")

	job, err = j.Run(jobs.Request{Folder: dir, Command: "check"})
	require.NoError(t, err)
	f = follow(t, job, 60*time.Second)
	require.NoError(t, f.end.Err, f.out)
	assert.Contains(t, f.out, "testing on "+urlOf(own)+"\n")
	assert.Contains(t, f.out, "e2e on "+urlOf(fresh)+"\n", "a step of check runs on a copy of its own too")
	assert.Equal(t, 4, pg.drops(fresh))
}

// blockingFile is a colony.yaml whose fresh commands wait until the file gate exists, once their
// database is migrated: two of them, and a migration that is a command.
func blockingFile(gate string) string {
	return `version: 1
services:
  db: { type: postgres, image: postgres:18.1-alpine, memory: 1g }
env:
  DATABASE_URL: ${services.db.url}
database:
  service: db
  migrate: { run: "echo migrating $COLONY_ENV on $DATABASE_URL" }
  seed:
    default: { run: "echo seeding on $DATABASE_URL" }
commands:
  test:e2e: { run: 'echo "e2e on $DATABASE_URL"; while [ ! -e ` + gate + ` ]; do sleep 0.01; done', database: fresh, cpu: 1, memory: 1g }
  check: [test:e2e]
extra:
  e2e:api: { run: 'echo "api on $DATABASE_URL"; while [ ! -e ` + gate + ` ]; do sleep 0.01; done', database: fresh, cpu: 1, memory: 1g }
`
}

func TestAFreshRunAskedAgainWaitsForTheEndOfTheFirst(t *testing.T) {
	t.Parallel()
	gate := filepath.Join(t.TempDir(), "gate")
	s := newStack(t, blockingFile(gate), nil)
	dir := s.env(t, "task_1")
	pg := newPostgres(t)
	j, _ := withFreshDatabases(t, s, pg)
	fresh := services.DatabaseOf(services.Environment{Name: "task_1", Fresh: "test:e2e"})
	logs := filepath.Join(s.paths.Root, "repos", "acme", "api", "logs", "task_1")

	first, err := j.Run(jobs.Request{Folder: dir, Command: "test:e2e"})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		data, _ := os.ReadFile(filepath.Join(logs, "test-e2e.log")) //nolint:gosec // a log of the test
		return strings.Contains(string(data), "e2e on")
	}, time.Minute, 10*time.Millisecond, "the first runs on its copy")
	second, err := j.Run(jobs.Request{Folder: dir, Command: "test:e2e"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(gate, nil, 0o600))

	require.ErrorIs(t, follow(t, first, time.Minute).end.Err, run.ErrReplaced)
	f := follow(t, second, time.Minute)
	require.NoError(t, f.end.Err, f.out)
	assert.Contains(t, f.out, "e2e on "+urlOf(fresh))
	assert.Equal(t, []string{"drop", "reach", "reach", "drop", "drop", "reach", "reach", "drop"}, pg.of(fresh),
		"the copy of each run dropped once it ended, never while the other ran on it")
}

func TestTwoFreshCommandsOfAnEnvironmentRunAtOnce(t *testing.T) {
	t.Parallel()
	gate := filepath.Join(t.TempDir(), "gate")
	s := newStack(t, blockingFile(gate), nil)
	dir := s.env(t, "task_1")
	pg := newPostgres(t)
	j, _ := withFreshDatabases(t, s, pg)

	e2e, err := j.Run(jobs.Request{Folder: dir, Command: "test:e2e"})
	require.NoError(t, err)
	api, err := j.Run(jobs.Request{Folder: dir, Command: "e2e:api"})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		running := 0
		for _, r := range s.queue.Snapshot().Running {
			if r.Run.Name == "test:e2e" || r.Run.Name == "e2e:api" {
				running++
			}
		}
		return running == 2
	}, time.Minute, 10*time.Millisecond, "both on their copies at once")
	require.NoError(t, os.WriteFile(gate, nil, 0o600))

	for _, job := range []*jobs.Job{e2e, api} {
		f := follow(t, job, time.Minute)
		require.NoError(t, f.end.Err, "never replacing the migration of the other: %s", f.out)
	}
	logs := filepath.Join(s.paths.Root, "repos", "acme", "api", "logs", "task_1")
	for _, command := range []string{"test-e2e", "e2e-api"} {
		fresh := services.DatabaseOf(services.Environment{Name: "task_1", Fresh: strings.Replace(command, "-", ":", 1)})
		assert.Equal(t, "migrating task_1 on "+urlOf(fresh)+"\n", contentOf(t, filepath.Join(logs, "colony-migrate-fresh-"+command+".log")),
			"each migration its own log")
	}
}

func TestTheTemplatesAreMigratedAndSeededOnBase(t *testing.T) {
	t.Parallel()
	s := newStack(t, freshFile, nil)
	dir := s.env(t, "task_1")
	pg := newPostgres(t)
	_, dbs := withFreshDatabases(t, s, pg)
	next := services.Database(services.TemplateRecord("acme/api", "default") + ":next")

	require.NoError(t, dbs.BuildTemplates(t.Context(), "acme/api", "default", dir))

	logs := filepath.Join(s.paths.Root, "repos", "acme", "api", "logs", "base-acme-api")
	assert.Equal(t, "migrating base-acme-api on "+urlOf(next)+"\n", contentOf(t, filepath.Join(logs, "colony-migrate.log")), "run as base/ runs, on the database of the template")
	assert.Equal(t, "seeding on "+urlOf(next)+"\n", contentOf(t, filepath.Join(logs, "colony-seed-default.log")))
	assert.Equal(t, []string{next + " " + services.Template("acme/api", "default")}, pg.promoted)
}

func TestTheMigrationsOfATemplateNeedARepository(t *testing.T) {
	t.Parallel()
	s := newStack(t, freshFile, nil)
	dir := s.env(t, "task_1")
	f, err := colonyfile.Parse([]byte(freshFile))
	require.NoError(t, err)
	runner := jobs.DatabaseRunner{Runner: s.runner, Registry: s.envs.Registry}

	_, err = runner.Run(t.Context(), database.Job{
		Env:  database.Environment{Environment: services.Environment{Name: services.TemplateRecord("acme/api", "default") + ":next", Repo: "acme"}, Dir: dir},
		File: f, Name: database.MigrateCommand,
	})

	require.Error(t, err)
}

func TestTheFreshHook(t *testing.T) {
	t.Parallel()
	s := newStack(t, freshFile, nil)
	dir := s.env(t, "task_1")
	f, err := colonyfile.Parse([]byte(freshFile))
	require.NoError(t, err)
	e := run.Environment{Name: "task_1", Repo: "acme/api", Worktree: dir}
	ctx := t.Context()

	got, end, err := jobs.Fresh(s.envs.Registry, nil, nil)(ctx, e, f, "test:e2e", io.Discard)
	require.NoError(t, err)
	end()
	assert.Equal(t, e, got, "a service without databases runs it on the environment's")

	dbs := dbmocks.NewDatabase(t)
	_, _, err = jobs.Fresh(s.envs.Registry, dbs, nil)(ctx, e, f, "test:e2e", io.Discard)
	require.ErrorIs(t, err, jobs.ErrNoProcesses, "its API cannot run on its database")

	dbs.EXPECT().Fresh(mock.Anything, mock.Anything, mock.Anything, "test:e2e", mock.Anything).
		Return(database.Environment{}, nil, errors.New("the template cannot be copied")).Once()
	_, _, err = jobs.Fresh(s.envs.Registry, dbs, nil)(ctx, e, withoutProcesses(f), "test:e2e", io.Discard)
	require.ErrorContains(t, err, "the template cannot be copied")

	_, _, err = jobs.Fresh(s.envs.Registry, dbs, nil)(ctx, run.Environment{Name: "gone"}, withoutProcesses(f), "test:e2e", io.Discard)
	require.Error(t, err, "an environment the registry does not have")
}

func TestAFreshRunWhoseProcessCannotStartDropsItsDatabase(t *testing.T) {
	t.Parallel()
	s := newStack(t, strings.Replace(freshFile, "start: manual", "start: never", 1), nil)
	dir := s.env(t, "task_1")
	pg := newPostgres(t)
	j, _ := withFreshDatabases(t, s, pg)
	fresh := services.DatabaseOf(services.Environment{Name: "task_1", Fresh: "test:e2e"})

	job, err := j.Run(jobs.Request{Folder: dir, Command: "test:e2e"})
	require.NoError(t, err)
	f := follow(t, job, 60*time.Second)

	require.ErrorIs(t, f.end.Err, proc.ErrNeverStarts)
	assert.NotContains(t, f.out, "e2e on")
	assert.Equal(t, 2, pg.drops(fresh), "dropped all the same")
}

// withoutProcesses is f, its e2e suite naming no process.
func withoutProcesses(f *colonyfile.File) *colonyfile.File {
	g := *f
	g.Commands = map[string]colonyfile.Command{}
	for name, c := range f.Commands {
		c.Processes = nil
		g.Commands[name] = c
	}
	return &g
}

// contentOf is the content of a file the test reads.
func contentOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // a file of the test
	require.NoError(t, err)
	return string(data)
}

// processState is the state of a process of the environment of dir.
func processState(t *testing.T, j *jobs.Jobs, dir, name string) string {
	t.Helper()
	all, err := j.Processes(dir)
	require.NoError(t, err)
	for _, st := range all {
		if st.Name == name {
			return st.State
		}
	}
	return ""
}
