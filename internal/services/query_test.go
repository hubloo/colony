package services_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/internal/services/compose"
)

// pgImage is the image of Postgres the tests run, when the engine of the Mac holds it already: a
// test never downloads one.
const pgImage = "postgres:18.1-alpine"

// pg is the Postgres the tests of this package share: one workspace of a root of its own, brought
// up by the first test that needs it, and removed once they all ran (TestMain).
var pg struct {
	once      sync.Once
	skip      string
	services  services.Services
	workspace string
	down      func()
}

func TestMain(m *testing.M) {
	code := m.Run()
	if pg.down != nil {
		pg.down()
	}
	os.Exit(code)
}

func pgFile() *colonyfile.File {
	return &colonyfile.File{Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: pgImage, Memory: 512 << 20}}}
}

// postgres starts the Postgres of the tests, or skips the test when the Mac has no engine of
// containers holding pgImage.
func postgres(t *testing.T) (services.Services, string) {
	t.Helper()
	pg.once.Do(func() {
		home, err := os.UserHomeDir()
		if err != nil {
			pg.skip = "no home to find an engine of containers in"
			return
		}
		docker, socket := compose.Engine(home)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := exec.CommandContext(ctx, docker, "--host", "unix://"+socket, "image", "inspect", pgImage).Run(); err != nil {
			pg.skip = "no engine of containers holding " + pgImage + " on this Mac: docker pull " + pgImage
			return
		}
		root, err := os.MkdirTemp("/tmp", "colony-services-")
		if err != nil {
			pg.skip = err.Error()
			return
		}
		containers := compose.New(home, os.Environ())
		pg.workspace = "test-" + strings.ToLower(rand.Text()[:10])
		pg.services = services.New(services.Options{Paths: machine.Paths{Root: root}, Containers: containers, Workspaces: &files{f: pgFile()}})
		pg.down = func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_ = containers.Down(ctx, pg.workspace)
			_ = os.RemoveAll(root)
		}
		if _, err := pg.services.Up(ctx, pg.workspace); err != nil {
			pg.skip = "the Postgres of the tests does not come up: " + err.Error()
		}
	})
	if pg.skip != "" {
		t.Skip(pg.skip)
	}
	return pg.services, pg.workspace
}

// database makes a database of its own, named after no other, holding what setup writes, and
// gives its address and its name.
func database(t *testing.T, setup string) (string, string) {
	t.Helper()
	s, workspace := postgres(t)
	name := "q_" + strings.ToLower(rand.Text()[:12])
	share, err := s.Share(t.Context(), workspace, services.Environment{Name: name}, pgFile())
	require.NoError(t, err)
	url := share.Values["services.db.url"]
	conn, err := pgx.Connect(t.Context(), url)
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	_, err = conn.Exec(t.Context(), setup)
	require.NoError(t, err)
	return url, share.Values["services.db.database"]
}

const lockers = `CREATE TABLE lockers (id int PRIMARY KEY, city text NOT NULL, note text);
INSERT INTO lockers VALUES (1, 'Quillon', NULL), (2, 'Port-Avel', 'by the bakery'), (12, 'Vernac', 'two
lines');`

func TestReadOnlyQueryPrintsTheRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url, _ := database(t, lockers)

	out, err := services.ReadOnlyQuery(ctx, url, "select count(*) from lockers")
	require.NoError(t, err)
	assert.Equal(t, "count\n-----\n3\n(1 row)\n", out)

	out, err = services.ReadOnlyQuery(ctx, url, "SELECT id, city, note FROM lockers ORDER BY id")
	require.NoError(t, err)
	assert.Equal(t, "id | city      | note\n"+
		"---+-----------+--------------\n"+
		"1  | Quillon   | NULL\n"+
		"2  | Port-Avel | by the bakery\n"+
		`12 | Vernac    | two\nlines`+"\n"+
		"(3 rows)\n", out)

	out, err = services.ReadOnlyQuery(ctx, url, "select city from lockers where id > 100")
	require.NoError(t, err)
	assert.Equal(t, "city\n----\n(0 rows)\n", out)

	out, err = services.ReadOnlyQuery(ctx, url, "show transaction_read_only")
	require.NoError(t, err)
	assert.Contains(t, out, "\non\n")

	out, err = services.ReadOnlyQuery(ctx, url, "set local work_mem = '8MB'")
	require.NoError(t, err)
	assert.Equal(t, "SET\n", out, "a statement without columns: its tag")
}

func TestReadOnlyQueryRefusesWhatWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url, _ := database(t, lockers)

	for _, statement := range []string{
		"insert into lockers values (3, 'Ostrel', null)",
		"update lockers set city = 'Ostrel'",
		"delete from lockers",
		"truncate lockers",
		"create table parcels (id int)",
		"create temporary table parcels (id int)",
		"alter table lockers add column size int",
		"drop table lockers",
		"select 1; delete from lockers",
		"commit; delete from lockers",
		"DO $$ BEGIN DELETE FROM lockers; END $$",
		"DO $$ BEGIN COMMIT; DELETE FROM lockers; END $$",
		"with gone as (delete from lockers returning id) select count(*) from gone",
	} {
		_, err := services.ReadOnlyQuery(ctx, url, statement)
		require.ErrorIs(t, err, services.ErrStatementFailed, statement)
	}
	_, err := services.ReadOnlyQuery(ctx, url, "insert into lockers values (3, 'Ostrel', null)")
	require.ErrorContains(t, err, "read-only transaction")

	out, err := services.ReadOnlyQuery(ctx, url, "select count(*), max(city) from lockers")
	require.NoError(t, err)
	assert.Equal(t, "count | max\n------+-------\n3     | Vernac\n(1 row)\n", out, "nothing changed")

	_, err = services.ReadOnlyQuery(ctx, url, "select * from nowhere")
	require.ErrorIs(t, err, services.ErrStatementFailed)
	assert.ErrorContains(t, err, `relation "nowhere" does not exist`)
}

func TestReadOnlyQueryReadsItsOwnDatabaseAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mine, _ := database(t, lockers)
	_, theirs := database(t, lockers+"\nINSERT INTO lockers VALUES (40, 'Ostrel', NULL);\nCREATE TABLE parcels (id int);")

	out, err := services.ReadOnlyQuery(ctx, mine, "select count(*) from lockers")
	require.NoError(t, err)
	assert.Equal(t, "count\n-----\n3\n(1 row)\n", out, "never the 4 lockers of the other")
	_, err = services.ReadOnlyQuery(ctx, mine, "select count(*) from parcels")
	require.ErrorIs(t, err, services.ErrStatementFailed, "a table of the other alone")
	_, err = services.ReadOnlyQuery(ctx, mine, `select count(*) from "`+theirs+`".public.lockers`)
	require.ErrorIs(t, err, services.ErrStatementFailed)
	assert.ErrorContains(t, err, "cross-database references are not implemented")
}

func TestQueryReadsTheDatabaseOfAWorkspace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, db := database(t, lockers)
	s, workspace := postgres(t)
	out, err := s.Query(ctx, workspace, "db", db, "select count(*) from lockers")
	require.NoError(t, err)
	assert.Equal(t, "count\n-----\n3\n(1 row)\n", out)
}

// tableOf is the text of a result without its last line, which counts its rows.
func tableOf(out string) string {
	return out[:strings.LastIndex(strings.TrimSuffix(out, "\n"), "\n")+1]
}

func TestReadOnlyQueryIsBounded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url, _ := database(t, "SELECT 1")

	out, err := services.ReadOnlyQuery(ctx, url, "select n from generate_series(1, 2000) n")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	assert.Len(t, lines, 2+services.QueryRows+1)
	assert.Equal(t, "500", lines[len(lines)-2])
	assert.Equal(t, "(the first 500 rows: narrow the statement, with fewer columns, where or limit, for the others)", lines[len(lines)-1])

	out, err = services.ReadOnlyQuery(ctx, url, "select repeat('é', 1200) as long")
	require.NoError(t, err)
	assert.Contains(t, out, "\n"+strings.Repeat("é", services.QueryValue)+"…\n(1 row)\n")

	// Lines of 3013 bytes from the hundredth row: 346 of them, the names and the rule hold in 1 MiB.
	out, err = services.ReadOnlyQuery(ctx, url, "select n, repeat('x', 1000) a, repeat('y', 1000) b, repeat('z', 1000) c from generate_series(1, 400) n")
	require.NoError(t, err)
	assert.LessOrEqual(t, len(tableOf(out)), services.QueryBytes, "wide rows: a bounded text")
	assert.Contains(t, out, "\n(the first 346 rows: narrow the statement, with fewer columns, where or limit, for the others)\n")

	// A long value in the first row widens its column on every line: 100 columns of 1000
	// characters make lines of 100298 bytes, 8 rows with the names and the rule.
	columns := make([]string, 100)
	for i := range columns {
		columns[i] = fmt.Sprintf("case when n = 1 then repeat('x', 1000) else 'y' end c%d", i+1)
	}
	out, err = services.ReadOnlyQuery(ctx, url, "select "+strings.Join(columns, ", ")+" from generate_series(1, 2000) n")
	require.NoError(t, err)
	assert.LessOrEqual(t, len(tableOf(out)), services.QueryBytes, "the spaces lining up the columns count")
	assert.Contains(t, out, "\n(the first 8 rows: narrow the statement, with fewer columns, where or limit, for the others)\n")
}

func TestReadOnlyQueryReachesNoDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, err := services.ReadOnlyQuery(ctx, "postgres://colony@127.0.0.1:1/t_none?connect_timeout=1", "select 1")
	require.Error(t, err)
	require.NotErrorIs(t, err, services.ErrStatementFailed, "no database to refuse it")
	_, err = services.ReadOnlyQuery(ctx, "not a url ::", "select 1")
	require.Error(t, err)
}

func TestQueryReachesThePublishedPortOfItsService(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newServices(t, &fakeContainers{}, dbFile())
	_, err := s.Query(ctx, "core", "db", "t_task_1", "select 1")
	require.ErrorIs(t, err, services.ErrNotOnMain, "never published: nothing to reach")
	_, err = s.Query(ctx, "core", "db", `t_task_1" ; drop`, "select 1")
	require.ErrorContains(t, err, "not an identifier")

	// Published on a port nothing listens on: it is that one it reaches.
	require.NoError(t, os.MkdirAll(folderOf(t, s, "core"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folderOf(t, s, "core"), "ports.json"), []byte(`{"db:5432":1}`), 0o600))
	_, err = s.Query(ctx, "core", "db", "t_task_1", "select 1")
	require.ErrorContains(t, err, "connect to t_task_1")
}
