package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
)

// Errors of the data of environments.
var (
	ErrChangedMigration = errors.New("MIGRATION_CHANGED")
	ErrNoAccount        = errors.New("SEED_WITHOUT_ACCOUNT")
	ErrNoSnapshot       = errors.New("SNAPSHOT_NOT_FOUND")
)

// TemplatePrefix starts the names of the templates: their database is their own, never copied
// from a template, and no environment holds it. No name of an environment holds a colon.
const TemplatePrefix = "tpl:"

// The tables Colony keeps in a database: the migrations it applied, and what a seed made.
const (
	AppliedTable = "colony_sql_applied"
	CatalogTable = "colony_seed_catalog"
)

// Group names the repositories writing into one database: the full name (owner/name) of the
// repository and of those of its owner it shares it with, sorted, each once, apart by a comma no
// name holds.
func Group(repo string, sharedWith []string) string {
	names := []string{repo}
	for _, r := range sharedWith {
		names = append(names, path.Dir(repo)+"/"+r)
	}
	slices.Sort(names)
	return strings.Join(slices.Compact(names), ",")
}

// TemplateRecord is the name a template of a group is built under for a scenario; its database is
// the template. Neither a group nor a scenario holds a colon.
func TemplateRecord(group, scenario string) string {
	return TemplatePrefix + group + ":" + scenario
}

// Template is the database of the template of a group for a scenario.
func Template(group, scenario string) string {
	return Database(TemplateRecord(group, scenario))
}

// psql runs a statement on a database of a postgres service.
func (s *workspaces) psql(ctx context.Context, workspace, service, db string, args ...string) (string, error) {
	return s.exec(ctx, workspace, service, append([]string{"psql", "-U", User, "-d", db, "-v", "ON_ERROR_STOP=1", "-tA"}, args...)...)
}

// exists says whether a database exists.
func (s *workspaces) exists(ctx context.Context, workspace, service, db string) (bool, error) {
	out, err := s.psql(ctx, workspace, service, User, "-c", "SELECT 1 FROM pg_database WHERE datname = '"+db+"'")
	return out == "1", err
}

// endConnections ends the connections to a database, which a copy of it and its renaming need
// none of.
func (s *workspaces) endConnections(ctx context.Context, workspace, service, db string) error {
	_, err := s.psql(ctx, workspace, service, User, "-c",
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '"+db+"' AND pid <> pg_backend_pid()")
	return err
}

// copyDatabase makes db a copy of from, after ending the connections to from.
func (s *workspaces) copyDatabase(ctx context.Context, workspace, service, from, db string) error {
	for _, name := range []string{from, db} {
		if !identifier.MatchString(name) {
			return fmt.Errorf("database %q: not an identifier", name)
		}
	}
	if err := s.endConnections(ctx, workspace, service, from); err != nil {
		return err
	}
	_, err := s.psql(ctx, workspace, service, User, "-c", `CREATE DATABASE "`+db+`" TEMPLATE "`+from+`"`)
	return err
}

// DropDatabase removes a database, its connections ended.
func (s *workspaces) DropDatabase(ctx context.Context, workspace, service, db string) error {
	if err := s.drop(ctx, workspace, service, db); err != nil {
		return err
	}
	s.gone(workspace, Part{Service: service, Name: db})
	return nil
}

// drop removes a database, its connections ended; one already gone is no error.
func (s *workspaces) drop(ctx context.Context, workspace, service, db string) error {
	if !identifier.MatchString(db) {
		return fmt.Errorf("database %q: not an identifier", db)
	}
	_, err := s.psql(ctx, workspace, service, User, "-c", `DROP DATABASE IF EXISTS "`+db+`" WITH (FORCE)`)
	return err
}

// asideOf is the name of the previous template while the next one takes its name.
func asideOf(template string) string { return derived("t_", template+":aside", unsafeName, "_") }

// Promote makes a template built under the name next the template. The previous one is renamed
// aside and the next one takes its name in one transaction, and only then is the previous one
// dropped: the environments copying the template always find one, and a failure keeps the
// previous one.
func (s *workspaces) Promote(ctx context.Context, workspace, service, next, template string) error {
	aside := asideOf(template)
	for _, name := range []string{next, template} {
		if !identifier.MatchString(name) {
			return fmt.Errorf("database %q: not an identifier", name)
		}
	}
	// One a promotion cut short left.
	if err := s.DropDatabase(ctx, workspace, service, aside); err != nil {
		return err
	}
	found, err := s.exists(ctx, workspace, service, template)
	if err != nil {
		return err
	}
	renames := []string{"-c", `ALTER DATABASE "` + next + `" RENAME TO "` + template + `"`}
	if found {
		if err := s.endConnections(ctx, workspace, service, template); err != nil {
			return err
		}
		renames = append([]string{"-c", `ALTER DATABASE "` + template + `" RENAME TO "` + aside + `"`}, renames...)
	}
	if err := s.endConnections(ctx, workspace, service, next); err != nil {
		return err
	}
	if _, err := s.psql(ctx, workspace, service, User, append([]string{"--single-transaction"}, renames...)...); err != nil {
		return err
	}
	s.gone(workspace, Part{Service: service, Name: next})
	return s.DropDatabase(ctx, workspace, service, aside)
}

// RunSQL runs files (paths on the Mac) on a database, each in a transaction of its own, stopping at
// the first error, which names the file. With record, each is a migration: one already applied is
// skipped, one applied whose content changed is refused, and each applied is noted in
// AppliedTable in its transaction.
func (s *workspaces) RunSQL(ctx context.Context, workspace, service, db string, files []string, record bool) error {
	if record {
		if _, err := s.psql(ctx, workspace, service, db, "-c",
			"CREATE TABLE IF NOT EXISTS "+AppliedTable+" (name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return err
		}
	}
	for _, file := range files {
		content, err := os.ReadFile(file) //nolint:gosec // a file of the repository its colony.yaml names
		if err != nil {
			return fmt.Errorf("sql %s: %w", file, err)
		}
		sum := sha256.Sum256(content)
		checksum := hex.EncodeToString(sum[:])
		name := path.Base(file)
		quoted := strings.ReplaceAll(name, "'", "''")
		if record {
			applied, err := s.psql(ctx, workspace, service, db, "-c", "SELECT checksum FROM "+AppliedTable+" WHERE name = '"+quoted+"'")
			if err != nil {
				return err
			}
			if applied == checksum {
				continue
			}
			if applied != "" {
				return fmt.Errorf("%w: %s was applied with another content; add a new file instead", ErrChangedMigration, name)
			}
		}
		remote := "/tmp/colony-" + checksum + ".sql"
		if err := s.containers.Copy(ctx, workspace, service, file, remote); err != nil {
			return fmt.Errorf("sql %s: %w", name, err)
		}
		args := []string{"--single-transaction", "-f", remote}
		if record {
			args = append(args, "-c", "INSERT INTO "+AppliedTable+" (name, checksum) VALUES ('"+quoted+"', '"+checksum+"')")
		}
		if _, err := s.psql(ctx, workspace, service, db, args...); err != nil {
			return fmt.Errorf("sql %s: %w", name, err)
		}
	}
	return nil
}

// Entry is a line of the catalog a seed writes: what it made, for the agents.
type Entry struct {
	Kind string          `json:"kind"`
	Name string          `json:"name"`
	Data json.RawMessage `json:"data"`
}

// Catalog reads CatalogTable of a database; kind narrows it, written as the seed writes it or in
// the plural ("account", "accounts"), empty for all.
func (s *workspaces) Catalog(ctx context.Context, workspace, service, db, kind string) ([]Entry, error) {
	where := ""
	if kind != "" {
		if !identifier.MatchString(kind) {
			return nil, fmt.Errorf("kind %q: not an identifier", kind)
		}
		kinds := "'" + kind + "'"
		if singular, ok := strings.CutSuffix(kind, "s"); ok && singular != "" {
			kinds += ", '" + singular + "'"
		}
		where = " WHERE kind IN (" + kinds + ")"
	}
	out, err := s.psql(ctx, workspace, service, db, "-c",
		"SELECT coalesce(json_agg(json_build_object('kind', kind, 'name', name, 'data', data) ORDER BY kind, name), '[]') FROM "+CatalogTable+where)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	return entries, nil
}

// snapshotOf is the database a snapshot of db is kept in.
func snapshotOf(db, name string) (string, error) {
	if !identifier.MatchString(name) {
		return "", fmt.Errorf("snapshot %q: lowercase letters, digits and _", name)
	}
	return derived("s_", db+":"+name, unsafeName, "_"), nil
}

// Snapshot keeps the database of an environment under a name, to restore later. The snapshot is a
// part of the environment, kept on its record before it is made, and given back with it.
func (s *workspaces) Snapshot(ctx context.Context, workspace string, e Environment, service, name string) error {
	db := Database(e.Name)
	snapshot, err := snapshotOf(db, name)
	if err != nil {
		return err
	}
	if err := s.hold(ctx, workspace, e, Part{Service: service, Type: Postgres, Name: snapshot}); err != nil {
		return err
	}
	if err := s.DropDatabase(ctx, workspace, service, snapshot); err != nil {
		return err
	}
	return s.copyDatabase(ctx, workspace, service, db, snapshot)
}

// Restore puts back the database of an environment as a snapshot kept it.
func (s *workspaces) Restore(ctx context.Context, workspace string, e Environment, service, name string) error {
	db := Database(e.Name)
	snapshot, err := snapshotOf(db, name)
	if err != nil {
		return err
	}
	found, err := s.exists(ctx, workspace, service, snapshot)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrNoSnapshot, name)
	}
	if err := s.DropDatabase(ctx, workspace, service, db); err != nil {
		return err
	}
	return s.copyDatabase(ctx, workspace, service, snapshot, db)
}
