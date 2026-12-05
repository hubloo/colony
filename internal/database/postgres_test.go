package database_test

import (
	"context"
	"crypto/rand"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/internal/services/compose"
)

// postgresImage is the image of Postgres the test runs, when the engine holds it already: a test
// never downloads one.
const postgresImage = "postgres:18.1-alpine"

// engineHome skips the test unless an engine of containers answers on the Mac and holds
// postgresImage, and returns the home it was found in.
func engineHome(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home to find an engine of containers in")
	}
	docker, socket := compose.Engine(home)
	if _, err := os.Stat(socket); err != nil {
		t.Skip("no engine of containers on this Mac")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, docker, "--host", "unix://"+socket, "image", "inspect", postgresImage).Run(); err != nil {
		t.Skipf("the engine of containers does not answer or holds no %s: docker pull %s", postgresImage, postgresImage)
	}
	return home
}

// mainFiles are the colony.yaml of the default branch of the repositories of every workspace.
type mainFiles map[string]*colonyfile.File

func (m mainFiles) Files(context.Context, string) (map[string]*colonyfile.File, error) {
	return m, nil
}

// parts keeps the parts of the services each environment holds, as its record does.
type parts struct {
	mu   sync.Mutex
	held map[string][]services.Part
}

func (p *parts) Held(_ context.Context, env string) ([]services.Part, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.held[env]), nil
}

func (p *parts) Provisioned(_ context.Context, env string, more []services.Part) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == nil {
		p.held = map[string][]services.Part{}
	}
	for _, part := range more {
		if !slices.Contains(p.held[env], part) {
			p.held[env] = append(p.held[env], part)
		}
	}
	return nil
}

const postgresFile = `version: 1
services:
  db: { type: postgres, image: ` + postgresImage + `, memory: 256m }
database:
  service: db
  migrate: { sql: [db/migrations/*.sql] }
  seed:
    default: { sql: [db/seed.sql] }
  rebuild_when: [db/**]
`

const postgresSeed = `insert into accounts values ('reader@example.test');
create table colony_seed_catalog (kind text, name text, data jsonb);
insert into colony_seed_catalog values ('account', 'reader', '{"email": "reader@example.test", "password": "a-password"}');
`

func TestTheDatabasesOfTheEnvironmentsOnThePostgresOfTheEngine(t *testing.T) {
	t.Parallel()
	home := engineHome(t)
	ctx := t.Context()
	// A short folder: the engine mounts the folder of the workspace.
	root, err := os.MkdirTemp("/tmp", "colony-db-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	workspace := "dbtest-" + strings.ToLower(rand.Text()[:10])
	containers := compose.New(home, os.Environ())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		assert.NoError(t, containers.Down(ctx, workspace), "every container of the test is removed")
	})
	base := t.TempDir()
	write(t, base, colonyfile.FileName, postgresFile)
	write(t, base, "db/migrations/0001-accounts.sql", "create table accounts (email text primary key);\n")
	write(t, base, "db/seed.sql", postgresSeed)
	f, err := colonyfile.Parse([]byte(postgresFile))
	require.NoError(t, err)
	records := &parts{}
	svc := services.New(services.Options{
		Paths: machine.Paths{Root: root}, Containers: containers, Workspaces: mainFiles{"acme/api": f}, Records: records,
	})
	dbs := database.New(database.Options{Data: svc, Records: &fakeRecords{}, Log: zerolog.Nop()})
	environment := func(name, dir string) database.Environment {
		return database.Environment{Environment: services.Environment{Name: name, Repo: "acme/api"}, Workspace: workspace, Dir: dir}
	}
	rows := func(db, statement string) string {
		t.Helper()
		out, err := svc.Query(ctx, workspace, "db", db, statement)
		require.NoError(t, err)
		return out
	}

	early := environment("early", base)
	require.NoError(t, dbs.Migrate(ctx, early, f, io.Discard, false))
	assert.NotContains(t, rows(services.Database("early"), "select email from accounts"), "reader",
		"made before its template: empty, then migrated")

	require.NoError(t, dbs.BuildTemplates(ctx, "acme/api", workspace, base))
	worktree := t.TempDir()
	write(t, worktree, colonyfile.FileName, postgresFile)
	write(t, worktree, "db/migrations/0001-accounts.sql", "create table accounts (email text primary key);\n")
	write(t, worktree, "db/migrations/0002-notes.sql", "create table notes (body text);\n")
	write(t, worktree, "db/seed.sql", postgresSeed)
	task := environment("task_1", worktree)
	require.NoError(t, dbs.Migrate(ctx, task, f, io.Discard, false))
	assert.Contains(t, rows(services.Database("task_1"), "select email from accounts"), "reader@example.test",
		"copied from the template of its scenario")
	assert.Contains(t, rows(services.Database("task_1"), "select count(*) from notes"), "0", "then migrated to its worktree")
	assert.NotContains(t, rows(services.Database("early"), "select email from accounts"), "reader", "one made before keeps its own")

	fresh, end, err := dbs.Fresh(ctx, task, f, "test:e2e", io.Discard)
	require.NoError(t, err)
	copied := services.DatabaseOf(fresh.Environment)
	assert.Contains(t, rows(copied, "select email from accounts"), "reader@example.test", "a copy of the template")
	assert.Contains(t, rows(copied, "select count(*) from notes"), "0", "migrated to the worktree")
	held, err := records.Held(ctx, "task_1")
	require.NoError(t, err)
	assert.Contains(t, held, services.Part{Service: "db", Type: services.Postgres, Name: copied}, "kept on the record of its environment")

	end()
	_, err = svc.Query(ctx, workspace, "db", copied, "select 1")
	require.Error(t, err, "dropped once the run ended")
	assert.Contains(t, rows(services.Database("task_1"), "select email from accounts"), "reader@example.test", "the environment's stays")

	require.NoError(t, svc.Release(ctx, workspace, held))
	_, err = svc.Query(ctx, workspace, "db", services.Database("task_1"), "select 1")
	require.Error(t, err, "given back with its environment")
	_, err = os.Stat(filepath.Join(root, "workspaces", workspace, "templates"))
	require.NoError(t, err, "the key of the templates kept in the folder of the workspace")
}
