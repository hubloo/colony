package jobs_test

import (
	"context"
	"errors"
	"io"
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
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/services"
	servicesmocks "github.com/hubloo/colony/internal/services/mocks"
	"github.com/hubloo/colony/internal/vars"
)

const databaseFile = `version: 1
services:
  db: { type: postgres, image: postgres:18.1-alpine, memory: 1g }
database:
  service: db
  migrate: { run: "echo migrating $COLONY_ENV" }
  seed:
    default: { sql: [] }
commands:
  test: { run: "echo testing", cpu: 1, memory: 1g }
  check: [test]
`

// withDatabases are the jobs of the stack s, migrating and answering colony db through dbs.
func withDatabases(s *stack, dbs database.Database) *jobs.Jobs {
	return jobs.New(jobs.Options{
		Envs: s.envs, Registry: s.envs.Registry, Runner: s.runner, Paths: s.paths, Queue: s.queue, Databases: dbs, Log: zerolog.Nop(),
	})
}

func TestColonyDbAsksTheDatabaseOfTheEnvironmentOfTheFolder(t *testing.T) {
	t.Parallel()
	s := newStack(t, databaseFile, nil)
	dir := s.env(t, "task_1")
	dbs := dbmocks.NewDatabase(t)
	dbs.EXPECT().Do(mock.Anything, mock.MatchedBy(func(e database.Environment) bool {
		return e.Name == "task_1" && e.Repo == "acme/api" && e.Dir == dir && e.Workspace == "default"
	}), mock.Anything, database.ActionSQL, "select 1", mock.Anything).Return(" ?column? \n 1\n", nil).Once()
	j := withDatabases(s, dbs)

	out, err := j.Database(t.Context(), filepath.Join(dir, "sub"), database.ActionSQL, "select 1", io.Discard)

	require.NoError(t, err)
	assert.Equal(t, " ?column? \n 1\n", out)
	_, err = j.Database(t.Context(), t.TempDir(), database.ActionSQL, "select 1", io.Discard)
	require.Error(t, err, "a folder in no environment")
}

func TestColonyDbWithoutADatabase(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")

	_, err := withDatabases(s, dbmocks.NewDatabase(t)).Database(t.Context(), dir, database.ActionMigrate, "", io.Discard)

	require.ErrorIs(t, err, database.ErrNoDatabase)
	_, err = s.jobs.Database(t.Context(), dir, database.ActionMigrate, "", io.Discard)
	require.ErrorIs(t, err, database.ErrNoDatabase, "a service that runs no databases")
}

// migrations is a Database that migrates by saying so, the second migration failing.
type migrations struct {
	database.Database
	mu    sync.Mutex
	count int
}

func (m *migrations) Migrate(_ context.Context, e database.Environment, _ *colonyfile.File, out io.Writer, force bool) error {
	m.mu.Lock()
	m.count++
	count := m.count
	m.mu.Unlock()
	if force {
		return errors.New("a migration Colony runs on its own is not forced")
	}
	_, _ = io.WriteString(out, "migrated "+e.Name+"\n")
	if count == 2 {
		return errors.New("migration 2 failed")
	}
	return nil
}

func TestTheDatabaseOfAnEnvironmentIsMigratedBeforeItsCommands(t *testing.T) {
	t.Parallel()
	s := newStack(t, databaseFile, nil)
	dir := s.env(t, "task_1")
	j := withDatabases(s, &migrations{})

	job, err := j.Run(jobs.Request{Folder: dir, Command: "test"})
	require.NoError(t, err)
	f := follow(t, job, 60*time.Second)
	require.NoError(t, f.end.Err)
	assert.Equal(t, "migrated task_1\ntesting\n", f.out)

	job, err = j.Run(jobs.Request{Folder: dir, Command: "test", Args: []string{"again"}})
	require.NoError(t, err)
	f = follow(t, job, 60*time.Second)
	require.ErrorContains(t, f.end.Err, "migration 2 failed", "the command does not run on a database not migrated")
	assert.NotContains(t, f.out, "testing")

	job, err = j.Run(jobs.Request{Folder: dir, Command: "install"})
	require.NoError(t, err)
	require.Equal(t, jobs.Ended, follow(t, job, 60*time.Second).how, "colony install migrates nothing")
}

func TestTheMigrationsThatAreCommandsRunThroughTheRunEngine(t *testing.T) {
	t.Parallel()
	s := newStack(t, databaseFile, nil)
	dir := s.env(t, "task_1")
	f, err := colonyfile.Parse([]byte(databaseFile))
	require.NoError(t, err)
	var out strings.Builder
	runner := jobs.DatabaseRunner{Runner: s.runner, Registry: s.envs.Registry}

	res, err := runner.Run(t.Context(), database.Job{
		Env:  database.Environment{Environment: services.Environment{Name: "task_1", Repo: "acme/api"}, Dir: dir},
		File: f, Name: database.MigrateCommand, Out: &out, Low: true,
	})

	require.NoError(t, err)
	assert.Zero(t, res.ExitCode)
	assert.Equal(t, filepath.Join(s.paths.Root, "repos", "acme", "api", "logs", "task_1", "colony-migrate.log"), res.Log)
	assert.Contains(t, out.String(), "migrating task_1\n")

	_, err = runner.Run(t.Context(), database.Job{Env: database.Environment{Environment: services.Environment{Name: "template:next"}}, File: f, Name: database.MigrateCommand})
	require.Error(t, err, "an environment the registry does not have")
	_, err = runner.Run(t.Context(), database.Job{Env: database.Environment{Environment: services.Environment{Name: "task_1"}, Dir: dir}, File: f, Name: "colony:seed:none"})
	require.ErrorIs(t, err, run.ErrUnknownCommand)
}

func TestTheCommandsOfAnEnvironmentReachItsServices(t *testing.T) {
	t.Parallel()
	s := newStack(t, databaseFile, nil)
	s.env(t, "task_1")
	f, err := colonyfile.Parse([]byte(databaseFile))
	require.NoError(t, err)
	svc := servicesmocks.NewServices(t)
	svc.EXPECT().Share(mock.Anything, "default", services.Environment{Name: "task_1", Repo: "acme/api", Redis: 1}, f).
		Return(services.Share{Values: vars.Values{"services.db.url": "postgres://127.0.0.1:5432/task_1"}}, nil).Once()
	values := jobs.Values(s.envs, nil, svc, nil)

	got, err := values(t.Context(), run.Environment{Name: "task_1", Repo: "acme/api"}, f)
	require.NoError(t, err)
	assert.Equal(t, "postgres://127.0.0.1:5432/task_1", got["services.db.url"])

	got, err = values(t.Context(), run.Environment{Name: "base-acme-api", Repo: "acme/api"}, f)
	require.NoError(t, err)
	assert.Empty(t, got, "base/ holds no part of the services")

	svc.EXPECT().Share(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(services.Share{}, errors.New("docker is not running")).Once()
	_, err = values(t.Context(), run.Environment{Name: "task_1", Repo: "acme/api"}, f)
	require.ErrorContains(t, err, "docker is not running")

	_, err = values(t.Context(), run.Environment{Name: "task_1", Repo: "not-a-repo"}, f)
	require.Error(t, err)
	_, err = values(t.Context(), run.Environment{Name: "task_1", Repo: "acme/unknown"}, f)
	require.Error(t, err)
	got, err = jobs.Values(s.envs, nil, nil, nil)(t.Context(), run.Environment{Name: "task_1", Repo: "acme/api"}, f)
	require.NoError(t, err)
	assert.Empty(t, got, "a service that runs no services")
}
