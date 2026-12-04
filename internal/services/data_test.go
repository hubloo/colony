package services_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/services"
)

func TestTemplateNames(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "acme/shop-api,acme/shop-api-v2", services.Group("acme/shop-api-v2", []string{"shop-api"}))
	assert.Equal(t, "acme/api", services.Group("acme/api", nil))
	assert.Equal(t, "acme/api", services.Group("acme/api", []string{"api"}), "each once")
	assert.Equal(t, "tpl:acme/api:default", services.TemplateRecord("acme/api", "default"))
	assert.Regexp(t, `^t_tpl_acme_api_default_[0-9a-f]{10}$`, services.Template("acme/api", "default"))
}

func dbFile() *colonyfile.File {
	return &colonyfile.File{
		Services: map[string]colonyfile.Service{"db": {Type: "postgres", Image: "postgres:18.1-alpine", Memory: gb}},
		Database: &colonyfile.Database{Service: "db", Seed: map[string]colonyfile.Step{"default": {}}},
	}
}

func TestAnEnvironmentIsCopiedFromItsTemplate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tpl, heavyTpl := services.Template("acme/api", "default"), services.Template("acme/api", "heavy")
	c := &fakeContainers{outputs: map[string]string{"datname = '" + tpl + "'": "1"}}
	e := services.Environment{Name: "task_1", Repo: "acme/api"}
	_, err := newServices(t, c, dbFile()).Share(ctx, "core", e, dbFile())
	require.NoError(t, err)
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`" TEMPLATE "`+tpl+`"`))
	assert.Equal(t, 1, c.called("pg_terminate_backend"))

	// The template of its scenario.
	c = &fakeContainers{outputs: map[string]string{"datname = '" + heavyTpl + "'": "1"}}
	heavy := e
	heavy.Scenario = "heavy"
	_, err = newServices(t, c, dbFile()).Share(ctx, "core", heavy, dbFile())
	require.NoError(t, err)
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`" TEMPLATE "`+heavyTpl+`"`))

	// No template yet: an empty database.
	c = &fakeContainers{}
	_, err = newServices(t, c, dbFile()).Share(ctx, "core", e, dbFile())
	require.NoError(t, err)
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`"`))
	assert.Equal(t, 0, c.called("TEMPLATE"))

	// A template's own database is never copied from a template, nor kept on a record.
	c = &fakeContainers{outputs: map[string]string{"datname = '" + tpl + "'": "1"}}
	o, r := options(t, c, dbFile())
	next := services.Environment{Name: services.TemplateRecord("acme/api", "default") + ":next", Repo: "acme/api"}
	_, err = services.New(o).Share(ctx, "core", next, dbFile())
	require.NoError(t, err)
	assert.Equal(t, 0, c.called("TEMPLATE"))
	assert.Empty(t, r.parts)

	for _, failing := range []string{"datname = '" + tpl + "'", "pg_terminate_backend"} {
		c = &fakeContainers{outputs: map[string]string{"datname = '" + tpl + "'": "1"}, failures: map[string]bool{failing: true}}
		_, err = newServices(t, c, dbFile()).Share(ctx, "core", e, dbFile())
		require.Error(t, err, failing)
	}
}

func writeSQL(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestRunSQL(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	first := writeSQL(t, dir, "0001-a.sql", "CREATE TABLE a ();")
	second := writeSQL(t, dir, "0002-b.sql", "CREATE TABLE b ();")

	c := &fakeContainers{}
	s := newServices(t, c, dbFile())
	require.NoError(t, s.RunSQL(ctx, "core", "db", "t_task_1", []string{first, second}, true))
	assert.Equal(t, 1, c.called("CREATE TABLE IF NOT EXISTS colony_sql_applied"))
	assert.Equal(t, 2, c.called("cp core "))
	assert.Equal(t, 2, c.called("--single-transaction"))
	assert.Equal(t, 1, c.called("INSERT INTO colony_sql_applied (name, checksum) VALUES ('0001-a.sql'"))

	// Applied with another content: refused.
	c = &fakeContainers{outputs: map[string]string{"WHERE name = '0001-a.sql'": "", "WHERE name = '0002-b.sql'": "other"}}
	err := newServices(t, c, dbFile()).RunSQL(ctx, "core", "db", "t_task_1", []string{first, second}, true)
	require.ErrorIs(t, err, services.ErrChangedMigration)

	// Seeds are not recorded.
	c = &fakeContainers{}
	require.NoError(t, newServices(t, c, dbFile()).RunSQL(ctx, "core", "db", "t_task_1", []string{first}, false))
	assert.Equal(t, 0, c.called("colony_sql_applied"))

	require.Error(t, newServices(t, &fakeContainers{}, dbFile()).RunSQL(ctx, "core", "db", "t_x", []string{filepath.Join(dir, "none.sql")}, false))
	for _, failing := range []string{"CREATE TABLE IF NOT EXISTS", "SELECT checksum", "cp ", "--single-transaction"} {
		err := newServices(t, &fakeContainers{failures: map[string]bool{failing: true}}, dbFile()).RunSQL(ctx, "core", "db", "t_x", []string{first}, true)
		require.Error(t, err, failing)
	}
}

func TestRunSQLSkipsWhatWasApplied(t *testing.T) {
	t.Parallel()
	file := writeSQL(t, t.TempDir(), "0001-a.sql", "x")
	// The checksum of "x".
	c := &fakeContainers{outputs: map[string]string{"SELECT checksum": "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"}}
	require.NoError(t, newServices(t, c, dbFile()).RunSQL(t.Context(), "core", "db", "t_x", []string{file}, true))
	assert.Equal(t, 0, c.called("cp "))
}

// cluster models the databases of a Postgres from the statements Colony runs, and notes each
// moment the template it watches is missing once it existed.
type cluster struct {
	databases map[string]bool
	template  string
	existed   bool
	missing   []string
}

var (
	createDB = regexp.MustCompile(`CREATE DATABASE "([a-z0-9_]+)"`)
	dropDB   = regexp.MustCompile(`DROP DATABASE IF EXISTS "([a-z0-9_]+)"`)
	renameDB = regexp.MustCompile(`ALTER DATABASE "([a-z0-9_]+)" RENAME TO "([a-z0-9_]+)"`)
	existsDB = regexp.MustCompile(`datname = '([a-z0-9_]+)'`)
)

func (c *cluster) answer(line string) (string, bool, error) {
	out := ""
	switch {
	case createDB.MatchString(line):
		c.databases[createDB.FindStringSubmatch(line)[1]] = true
	case dropDB.MatchString(line):
		delete(c.databases, dropDB.FindStringSubmatch(line)[1])
	case renameDB.MatchString(line):
		// The renames of a line are one transaction: all of them, or none.
		after := maps.Clone(c.databases)
		for _, m := range renameDB.FindAllStringSubmatch(line, -1) {
			if !after[m[1]] || after[m[2]] {
				return "", true, errors.New("ERROR: cannot rename " + m[1] + " to " + m[2])
			}
			delete(after, m[1])
			after[m[2]] = true
		}
		c.databases = after
	case existsDB.MatchString(line) && !strings.Contains(line, "pg_terminate_backend"):
		if c.databases[existsDB.FindStringSubmatch(line)[1]] {
			out = "1"
		}
	default:
		return "", false, nil
	}
	c.existed = c.existed || c.databases[c.template]
	if c.existed && !c.databases[c.template] {
		c.missing = append(c.missing, line)
	}
	return out, true, nil
}

func TestPromotingATemplateNeverLeavesItMissing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	template := services.Template("acme/api", "default")
	next, aside := services.Database(services.TemplateRecord("acme/api", "default")+":next"), services.AsideOf(template)
	pg := &cluster{databases: map[string]bool{template: true, next: true}, template: template}
	c := &fakeContainers{answer: pg.answer}
	s := newServices(t, c, dbFile())

	require.NoError(t, s.Promote(ctx, "core", "db", next, template))
	assert.Empty(t, pg.missing, "an environment copying the template always finds it")
	assert.Equal(t, map[string]bool{template: true}, pg.databases, "the next one in, the previous one gone")
	assert.Equal(t, 1, c.called(`--single-transaction -c ALTER DATABASE "`+template+`" RENAME TO "`+aside+`" -c ALTER DATABASE "`+next+`" RENAME TO "`+template+`"`),
		"the previous one aside and the next one in, in one transaction")

	// The first template of a group: nothing to put aside.
	pg = &cluster{databases: map[string]bool{next: true}, template: template}
	c = &fakeContainers{answer: pg.answer}
	require.NoError(t, newServices(t, c, dbFile()).Promote(ctx, "core", "db", next, template))
	assert.Equal(t, map[string]bool{template: true}, pg.databases)

	// One a promotion cut short left aside is dropped first.
	pg = &cluster{databases: map[string]bool{template: true, next: true, aside: true}, template: template}
	c = &fakeContainers{answer: pg.answer}
	require.NoError(t, newServices(t, c, dbFile()).Promote(ctx, "core", "db", next, template))
	assert.Empty(t, pg.missing)
	assert.Equal(t, map[string]bool{template: true}, pg.databases)

	// The next one cannot take its name: the previous one stays.
	pg = &cluster{databases: map[string]bool{template: true}, template: template}
	c = &fakeContainers{answer: pg.answer}
	err := newServices(t, c, dbFile()).Promote(ctx, "core", "db", next, template)
	require.ErrorContains(t, err, "cannot rename "+next)
	assert.Equal(t, map[string]bool{template: true}, pg.databases, "the previous template kept")
	assert.Empty(t, pg.missing)

	require.Error(t, s.Promote(ctx, "core", "db", "bad-name", template))
	for _, failing := range []string{`DROP DATABASE IF EXISTS "` + aside + `"`, "datname", "datname = '" + template + "' AND", "datname = '" + next + "' AND", "--single-transaction"} {
		pg = &cluster{databases: map[string]bool{template: true, next: true}, template: template}
		c = &fakeContainers{answer: pg.answer, failures: map[string]bool{failing: true}}
		require.Error(t, newServices(t, c, dbFile()).Promote(ctx, "core", "db", next, template), failing)
		assert.True(t, pg.databases[template], "the previous template kept: %s", failing)
	}
}

func TestDropDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := &fakeContainers{}
	s := newServices(t, c, dbFile())
	require.NoError(t, s.DropDatabase(ctx, "core", "db", "t_task_1"))
	assert.Equal(t, 1, c.called(`DROP DATABASE IF EXISTS "t_task_1" WITH (FORCE)`))
	require.Error(t, s.DropDatabase(ctx, "core", "db", "bad-name"))
}

func TestCatalog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := &fakeContainers{outputs: map[string]string{"colony_seed_catalog": `[{"kind":"account","name":"reader","data":{"email":"reader@example.test"}}]`}}
	s := newServices(t, c, dbFile())
	entries, err := s.Catalog(ctx, "core", "db", "t_task_1", "account")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "reader", entries[0].Name)
	assert.Equal(t, 1, c.called("WHERE kind IN ('account')"))
	_, err = s.Catalog(ctx, "core", "db", "t_task_1", "accounts")
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("WHERE kind IN ('accounts', 'account')"), "a kind in the plural")
	_, err = s.Catalog(ctx, "core", "db", "t_task_1", "address")
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("WHERE kind IN ('address', 'addres')"), "a kind ending with s, as it is written too")

	_, err = s.Catalog(ctx, "core", "db", "t_task_1", "bad kind")
	require.Error(t, err)
	_, err = newServices(t, &fakeContainers{outputs: map[string]string{"colony_seed_catalog": "nope"}}, dbFile()).Catalog(ctx, "core", "db", "t", "")
	require.Error(t, err)
	_, err = newServices(t, &fakeContainers{failures: map[string]bool{"colony_seed_catalog": true}}, dbFile()).Catalog(ctx, "core", "db", "t", "")
	require.Error(t, err)
}

func TestSnapshotAndRestore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	before, err := services.SnapshotOf(db1, "before")
	require.NoError(t, err)
	assert.Regexp(t, `^s_t_task_1_[0-9a-f]{10}_before_[0-9a-f]{10}$`, before)
	other, err := services.SnapshotOf(db1+"_before", "x")
	require.NoError(t, err)
	assert.NotEqual(t, before, other, "a snapshot never takes the name of another")
	c := &fakeContainers{outputs: map[string]string{"datname = '" + before + "'": "1"}}
	o, r := options(t, c, dbFile())
	s := services.New(o)
	require.NoError(t, s.Snapshot(ctx, "core", env1, "db", "before"))
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+before+`" TEMPLATE "`+db1+`"`))
	snapshot := services.Part{Service: "db", Type: "postgres", Name: before}
	assert.Equal(t, []services.Part{snapshot}, r.held(), "a part of its environment, given back with it")
	require.NoError(t, s.Restore(ctx, "core", env1, "db", "before"))
	assert.Equal(t, 1, c.called(`CREATE DATABASE "`+db1+`" TEMPLATE "`+before+`"`))
	require.NoError(t, s.Release(ctx, "core", r.held()))
	assert.Equal(t, 3, c.called(`DROP DATABASE IF EXISTS "`+before+`"`), "a leftover before, the one it replaced, then given back")

	err = newServices(t, &fakeContainers{}, dbFile()).Restore(ctx, "core", env1, "db", "none")
	require.ErrorIs(t, err, services.ErrNoSnapshot)
	for _, failing := range []string{"datname", "DROP DATABASE"} {
		c := &fakeContainers{outputs: map[string]string{"datname = '" + before + "'": "1"}, failures: map[string]bool{failing: true}}
		require.Error(t, newServices(t, c, dbFile()).Restore(ctx, "core", env1, "db", "before"), failing)
	}
	require.Error(t, newServices(t, &fakeContainers{failures: map[string]bool{"DROP DATABASE": true}}, dbFile()).Snapshot(ctx, "core", env1, "db", "x"))
	require.Error(t, newServices(t, &fakeContainers{}, dbFile()).Snapshot(ctx, "core", env1, "db", "bad-name"), "a snapshot named outside identifiers")
	require.Error(t, newServices(t, &fakeContainers{}, dbFile()).Restore(ctx, "core", env1, "db", "bad-name"))
	o, r = options(t, &fakeContainers{}, dbFile())
	r.err = errors.New("registry down")
	require.ErrorContains(t, services.New(o).Snapshot(ctx, "core", env1, "db", "x"), "registry down", "a snapshot not kept on the record is not made")
}
