// Package database migrates and seeds the databases of the environments, builds on base/ the
// templates they are copied from, one per scenario of seed, and answers what an agent asks of the
// database of its environment: colony db migrate, reset, snapshot, restore and sql, and colony
// data (docs/services.md).
package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Errors of the databases of the environments.
var (
	// ErrNoDatabase is returned when the colony.yaml of an environment declares no database.
	ErrNoDatabase = errors.New("NO_DATABASE")
	// ErrSeed is returned when a migration or a seed that is a command failed.
	ErrSeed = errors.New("SEED_FAILED")
	// ErrInvalidArgument is returned for an action an agent asks that names nothing Colony has: an
	// action, a scenario, a snapshot, an empty statement.
	ErrInvalidArgument = errors.New("INVALID_ARGUMENT")
)

// The commands of Colony's own that migrate and seed a database, which the run engine runs as any
// other command (StepCommand). The migration of the database of a fresh run is named after its
// command: it never replaces in the queue, nor shares a log with, the migration of its
// environment or that of another command.
const (
	MigrateCommand     = "colony:migrate"
	FreshMigratePrefix = MigrateCommand + ":fresh:"
	SeedPrefix         = "colony:seed:"
)

// The actions an agent asks of the database of its environment.
const (
	ActionMigrate  = "migrate"
	ActionReset    = "reset"
	ActionSnapshot = "snapshot"
	ActionRestore  = "restore"
	ActionSQL      = "sql"
	ActionData     = "data"
)

// Database migrates and seeds the databases of the environments and builds their templates.
type Database interface {
	// Migrate brings the database of an environment to the migrations of its worktree when they,
	// or the databases of its workspace, changed since it was last migrated, or when force. A
	// migration asked for (force) keeps what it writes in the tracked files (a dump of the
	// schema); one Colony runs on its own puts it back.
	Migrate(ctx context.Context, env Environment, f *colonyfile.File, out io.Writer, force bool) error
	// BuildTemplates builds again the templates of a repository on its base/ (dir), one per
	// scenario of seed, when the files they come from or the database section of its colony.yaml
	// changed, or the databases of the workspace were made again: migrations then seed, into a
	// database apart, swapped in only once it holds an account. The services of the workspace are
	// brought up only to build them. A failure keeps the previous templates, and is tried again
	// once what they are built from changes, or RetryTemplatesAfter later. The repositories
	// sharing a database build its templates one after the other, each when its own files change.
	BuildTemplates(ctx context.Context, repo, workspace, dir string) error
	// Do runs an action an agent asks on the database of its environment and gives what to print:
	// migrate, reset [scenario], snapshot <name>, restore <name>, sql <statement>, data [kind].
	Do(ctx context.Context, env Environment, f *colonyfile.File, action, arg string, out io.Writer) (string, error)
	// Fresh gives a run of a command with database: fresh a database of its own: a copy of the
	// template of the scenario of its environment, migrated to its worktree. It returns the
	// environment the run reaches it as, and the end of the run, which drops it. Two runs of a
	// command of an environment take turns, the second from the end of the first.
	Fresh(ctx context.Context, env Environment, f *colonyfile.File, command string, out io.Writer) (Environment, func(), error)
}

// Environment is what the databases know of an environment.
type Environment struct {
	services.Environment
	Workspace string
	// Dir is its worktree.
	Dir string
	// Migrated is the key of the migrations its database was last brought to, as its record keeps
	// it.
	Migrated string
}

// Data is what the databases need of the services of the workspaces.
type Data interface {
	Up(ctx context.Context, workspace string) (map[string]services.Declared, error)
	Share(ctx context.Context, workspace string, env services.Environment, f *colonyfile.File) (services.Share, error)
	RunSQL(ctx context.Context, workspace, service, db string, files []string, record bool) error
	Promote(ctx context.Context, workspace, service, next, template string) error
	DropDatabase(ctx context.Context, workspace, service, db string) error
	Catalog(ctx context.Context, workspace, service, db, kind string) ([]services.Entry, error)
	Query(ctx context.Context, workspace, service, db, statement string) (string, error)
	Snapshot(ctx context.Context, workspace string, env services.Environment, service, name string) error
	Restore(ctx context.Context, workspace string, env services.Environment, service, name string) error
	Folder(workspace string) (string, error)
	Generation(workspace string) string
}

// Runner runs a command of Colony's own for an environment as any command runs: in the queue, in
// its worktree, with its variables, the tracked files it changes put back unless Keep.
type Runner interface {
	Run(ctx context.Context, job Job) (Result, error)
}

// Job is a migration or a seed that is a command of the repository.
type Job struct {
	Env  Environment
	File *colonyfile.File
	// Name is MigrateCommand, or SeedPrefix and a scenario.
	Name    string
	Command colonyfile.Command
	Out     io.Writer
	// Keep leaves in the tracked files what the command writes there.
	Keep bool
	// Low runs it at the priority of base/, behind the commands of the environments.
	Low bool
}

// Result is how a job ended.
type Result struct {
	ExitCode int
	// Log is where its output is kept.
	Log string
}

// Records keeps what the databases change on the record of an environment, as the manager of the
// environments does.
type Records interface {
	// MarkMigrated keeps the key of the migrations its database was brought to.
	MarkMigrated(env, key string) error
	// SetData keeps the scenario of seed its database is copied from, its migrations to be applied
	// again.
	SetData(env, scenario string) error
}

// Options are what the databases need.
type Options struct {
	Data    Data
	Runner  Runner
	Records Records
	Log     zerolog.Logger
	// EndWithin bounds the drop of the database of a fresh run once it ends; zero is
	// DefaultEndWithin.
	EndWithin time.Duration
	// Now is the clock of the builds of templates that failed; time.Now when nil.
	Now func() time.Time
}

// RetryTemplatesAfter is how long a build of templates that failed waits to be tried again for the
// same files: a pass of base/ every few minutes does not try again, nor log again, a seed that
// fails or an engine of containers that does not run.
const RetryTemplatesAfter = time.Hour

// DefaultEndWithin is how long the end of a fresh run waits for its database to be dropped: the
// run is over, and env rm drops one left.
const DefaultEndWithin = time.Minute

// New returns the databases of the environments.
func New(o Options) Database {
	if o.EndWithin <= 0 {
		o.EndWithin = DefaultEndWithin
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &databases{
		data:      o.Data,
		runner:    o.Runner,
		records:   o.Records,
		log:       o.Log.With().Str("module", "database").Logger(),
		migrating: map[string]*migration{},
		turns:     map[string]chan struct{}{},
		failed:    map[string]failure{},
		endWithin: o.EndWithin,
		now:       o.Now,
	}
}

type databases struct {
	data    Data
	runner  Runner
	records Records
	log     zerolog.Logger

	// endWithin bounds the drop of the database of a fresh run once it ends.
	endWithin time.Duration

	// mu holds migrating.
	mu sync.Mutex
	// migrating holds the migration of each environment in flight.
	migrating map[string]*migration
	// waiting, when set, is told each time a caller starts to wait for the migration in flight.
	waiting func(env string)
	// turns holds the turn of each group of a workspace to build its templates, the repositories
	// sharing a database (shared_with) building them on one name, and that of each command of an
	// environment to hold its database of a fresh run, made and dropped under one name.
	turns map[string]chan struct{}
	// failed holds, by the file of their key, the templates whose build failed: tried again once
	// their key changes, or RetryTemplatesAfter later.
	failed map[string]failure
	now    func() time.Time
}

// failure is a build of templates that failed: for what key, and when.
type failure struct {
	key string
	at  time.Time
}

// migration is the migration of an environment in flight: done is closed once it ends, err set
// before.
type migration struct {
	done chan struct{}
	key  string
	err  error
}

// StepCommand is the command a migration or a seed of a file runs, by its name.
func StepCommand(f *colonyfile.File, name string) (colonyfile.Command, bool) {
	if f.Database == nil {
		return colonyfile.Command{}, false
	}
	run := ""
	if name == MigrateCommand || strings.HasPrefix(name, FreshMigratePrefix) {
		run = f.Database.Migrate.Run
	} else if scenario, ok := strings.CutPrefix(name, SeedPrefix); ok {
		run = f.Database.Seed[scenario].Run
	}
	if run == "" {
		return colonyfile.Command{}, false
	}
	return colonyfile.Command{Run: run, CPU: 1, Memory: 1 << 30, Timeout: colonyfile.Duration(10 * time.Minute)}, true
}

// dataKey is the key of what is built on the databases of a workspace from the files of a
// worktree: built again when they change, or when the databases were made again (Generation). The
// services are brought up first: one made again as they come up changes the generation.
func (d *databases) dataKey(ctx context.Context, workspace, dir string, f *colonyfile.File) (string, error) {
	if _, err := d.data.Up(ctx, workspace); err != nil {
		return "", err
	}
	return d.generationKey(workspace, dir, f)
}

// generationKey is dataKey as the generation of the workspace is now, its services left as they
// are.
func (d *databases) generationKey(workspace, dir string, f *colonyfile.File) (string, error) {
	key, err := filesKey(dir, f.Database.RebuildWhen)
	if err != nil {
		return "", err
	}
	if gen := d.data.Generation(workspace); gen != "" {
		key += "@" + gen
	}
	return key, nil
}

// filesKey hashes the files of a worktree the patterns name (path/** for a whole folder), in order.
func filesKey(dir string, patterns []string) (string, error) {
	var files []string
	for _, p := range patterns {
		matches, err := doublestar.Glob(os.DirFS(dir), p, doublestar.WithFilesOnly(), doublestar.WithFailOnIOErrors())
		if err != nil {
			return "", fmt.Errorf("key %s: %w", p, err)
		}
		files = append(files, matches...)
	}
	slices.Sort(files)
	h := sha256.New()
	for _, rel := range slices.Compact(files) {
		_, _ = io.WriteString(h, rel+"\x00")
		data, err := fs.ReadFile(os.DirFS(dir), rel)
		if err != nil {
			return "", fmt.Errorf("key %s: %w", rel, err)
		}
		_, _ = h.Write(data)
		_, _ = io.WriteString(h, "\x00")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sqlFiles lists the files of a worktree the patterns name, in order of their names.
func sqlFiles(dir string, patterns []string) ([]string, error) {
	var files []string
	for _, p := range patterns {
		matches, err := doublestar.FilepathGlob(filepath.Join(dir, p), doublestar.WithFilesOnly())
		if err != nil {
			return nil, fmt.Errorf("sql %s: %w", p, err)
		}
		slices.SortFunc(matches, func(a, b string) int { return strings.Compare(filepath.Base(a), filepath.Base(b)) })
		files = append(files, matches...)
	}
	return files, nil
}

// step runs a migration or a seed on the database of the environment of job: a command run as
// job, or SQL files.
func (d *databases) step(ctx context.Context, job Job, st colonyfile.Step, record bool) error {
	if st.Run != "" {
		job.Command, _ = StepCommand(job.File, job.Name)
		res, err := d.runner.Run(ctx, job)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("%w: %s, see %s", ErrSeed, job.Name, res.Log)
		}
		return nil
	}
	files, err := sqlFiles(job.Env.Dir, st.SQL)
	if err != nil || len(files) == 0 {
		return err
	}
	ws := job.Env.Workspace
	if _, err := d.data.Share(ctx, ws, job.Env.Environment, job.File); err != nil {
		return err
	}
	return d.data.RunSQL(ctx, ws, job.File.Database.Service, services.DatabaseOf(job.Env.Environment), files, record)
}

// Migrate brings the database of an environment to the migrations of its worktree. Two commands
// of an environment at once wait for the same migration.
func (d *databases) Migrate(ctx context.Context, e Environment, f *colonyfile.File, out io.Writer, force bool) error {
	if f.Database == nil {
		return nil
	}
	key, err := d.dataKey(ctx, e.Workspace, e.Dir, f)
	if err != nil {
		return err
	}
	for {
		d.mu.Lock()
		if m, ok := d.migrating[e.Name]; ok {
			waiting := d.waiting
			d.mu.Unlock()
			if waiting != nil {
				waiting(e.Name)
			}
			select {
			case <-m.done:
				// The migration it waited for is the one it would run: only a caller that waited
				// for it trusts it, never one that comes after, whose record may be another's.
				if !force && m.err == nil && m.key == key {
					return nil
				}
				continue
			case <-ctx.Done():
				return fmt.Errorf("wait for the migration of %s: %w", e.Name, ctx.Err())
			}
		}
		if !force && key == e.Migrated {
			d.mu.Unlock()
			return nil
		}
		m := &migration{done: make(chan struct{}), key: key}
		d.migrating[e.Name] = m
		d.mu.Unlock()

		err := d.step(ctx, Job{Env: e, File: f, Name: MigrateCommand, Out: out, Keep: force}, f.Database.Migrate, true)
		if err == nil {
			err = d.records.MarkMigrated(e.Name, key)
		}

		d.mu.Lock()
		m.err = err
		delete(d.migrating, e.Name)
		close(m.done)
		d.mu.Unlock()
		return err
	}
}

// templateKey is where the key of the files a repository built the templates of its group from is
// kept, under a name no other group nor repository has: the repositories sharing a database each
// build them again when their own files change, never each time the other built them.
func (d *databases) templateKey(workspace, group, repo string) (string, error) {
	folder, err := d.data.Folder(workspace)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(group + "\x00" + repo))
	return filepath.Join(folder, "templates", hex.EncodeToString(sum[:8])+".key"), nil
}

// buildKey is the key of the templates a repository builds from its base/ (dir): the files of
// rebuild_when, the generation of the workspace as it is now, and the section of the database, a
// scenario added or another migration command building them again whatever the files.
func (d *databases) buildKey(workspace, dir string, f *colonyfile.File) (string, error) {
	key, err := d.generationKey(workspace, dir, f)
	if err != nil {
		return "", err
	}
	section, err := json.Marshal(f.Database)
	if err != nil {
		return "", fmt.Errorf("template key: %w", err)
	}
	sum := sha256.Sum256(section)
	return key + "#" + hex.EncodeToString(sum[:]), nil
}

// BuildTemplates builds again the templates of a repository on its base/.
func (d *databases) BuildTemplates(ctx context.Context, repo, workspace, dir string) error {
	f, err := colonyfile.Load(filepath.Join(dir, colonyfile.FileName))
	if errors.Is(err, os.ErrNotExist) || (err == nil && f.Database == nil) {
		return nil
	}
	if err != nil {
		return err
	}
	group := services.Group(repo, f.Database.SharedWith)
	release, err := d.turn(ctx, "templates\x00"+workspace+"\x00"+group, "the templates of "+group+" being built")
	if err != nil {
		return err
	}
	defer release()
	keyFile, err := d.templateKey(workspace, group, repo)
	if err != nil {
		return err
	}
	// Compared before the services are brought up: a pass of base/ with nothing to build starts
	// no container, and tries no engine that is not running.
	key, err := d.buildKey(workspace, dir, f)
	if err != nil {
		return err
	}
	if kept, err := os.ReadFile(keyFile); err == nil && string(kept) == key { //nolint:gosec // a file of the root
		return nil
	}
	d.mu.Lock()
	failed, ok := d.failed[keyFile]
	d.mu.Unlock()
	if ok && failed.key == key && d.now().Sub(failed.at) < RetryTemplatesAfter {
		return nil
	}
	err = d.build(ctx, repo, workspace, dir, f, group, keyFile)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.failed[keyFile] = failure{key: key, at: d.now()}
		return err
	}
	delete(d.failed, keyFile)
	return nil
}

// build brings the services of the workspace up, then builds each template of a repository and
// keeps the key they were built for, as the generation is once they are up.
func (d *databases) build(ctx context.Context, repo, workspace, dir string, f *colonyfile.File, group, keyFile string) error {
	if _, err := d.data.Up(ctx, workspace); err != nil {
		return err
	}
	key, err := d.buildKey(workspace, dir, f)
	if err != nil {
		return err
	}
	for _, scenario := range slices.Sorted(maps.Keys(f.Database.Seed)) {
		if err := d.buildTemplate(ctx, repo, workspace, dir, f, group, scenario); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(keyFile), 0o750); err != nil {
		return fmt.Errorf("template key: %w", err)
	}
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		return fmt.Errorf("template key: %w", err)
	}
	return nil
}

// turn waits for the turn named key, until ctx ends, and returns what gives it to the next; what
// names what holds it.
func (d *databases) turn(ctx context.Context, key, what string) (func(), error) {
	d.mu.Lock()
	turn, ok := d.turns[key]
	if !ok {
		turn = make(chan struct{}, 1)
		d.turns[key] = turn
	}
	d.mu.Unlock()
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for %s: %w", what, ctx.Err())
	}
}

func (d *databases) buildTemplate(ctx context.Context, repo, workspace, dir string, f *colonyfile.File, group, scenario string) error {
	next := Environment{
		Environment: services.Environment{Name: services.TemplateRecord(group, scenario) + ":next", Repo: repo},
		Workspace:   workspace,
		Dir:         dir,
	}
	service, db := f.Database.Service, services.Database(next.Name)
	if err := d.data.DropDatabase(ctx, workspace, service, db); err != nil {
		return err
	}
	job := Job{Env: next, File: f, Name: MigrateCommand, Out: io.Discard, Low: true}
	if err := d.step(ctx, job, f.Database.Migrate, true); err != nil {
		return fmt.Errorf("template %s of %s: %w", scenario, group, err)
	}
	seed := f.Database.Seed[scenario]
	job.Name = SeedPrefix + scenario
	if err := d.step(ctx, job, seed, false); err != nil {
		return fmt.Errorf("template %s of %s: %w", scenario, group, err)
	}
	if seed.Run != "" || len(seed.SQL) > 0 {
		accounts, err := d.data.Catalog(ctx, workspace, service, db, "account")
		if err != nil {
			return fmt.Errorf("template %s of %s: the seed wrote no %s: %w", scenario, group, services.CatalogTable, err)
		}
		if len(accounts) == 0 {
			return fmt.Errorf("%w: template %s of %s, %s names no account", services.ErrNoAccount, scenario, group, services.CatalogTable)
		}
	}
	return d.data.Promote(ctx, workspace, service, db, services.Template(group, scenario))
}

// Do runs an action an agent asks on the database of its environment.
func (d *databases) Do(ctx context.Context, e Environment, f *colonyfile.File, action, arg string, out io.Writer) (string, error) {
	if f.Database == nil {
		return "", fmt.Errorf("%w: its colony.yaml declares no database", ErrNoDatabase)
	}
	service, db := f.Database.Service, services.Database(e.Name)
	switch action {
	case ActionMigrate:
		if err := d.Migrate(ctx, e, f, out, true); err != nil {
			return "", err
		}
		return "migrated " + db + "\n", nil
	case ActionReset:
		return d.reset(ctx, e, f, arg, out)
	case ActionSnapshot, ActionRestore:
		if !snapshotName(arg) {
			return "", fmt.Errorf("%w: a snapshot is named with lowercase letters, digits and _, 40 at most", ErrInvalidArgument)
		}
		if _, err := d.data.Share(ctx, e.Workspace, e.Environment, f); err != nil {
			return "", err
		}
		if action == ActionSnapshot {
			return "snapshot " + arg + " kept\n", d.data.Snapshot(ctx, e.Workspace, e.Environment, service, arg)
		}
		return "restored " + arg + "\n", d.data.Restore(ctx, e.Workspace, e.Environment, service, arg)
	case ActionData:
		if _, err := d.data.Share(ctx, e.Workspace, e.Environment, f); err != nil {
			return "", err
		}
		entries, err := d.data.Catalog(ctx, e.Workspace, service, db, arg)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(entries)
		return string(data) + "\n", nil
	case ActionSQL:
		if strings.TrimSpace(arg) == "" {
			return "", fmt.Errorf("%w: colony db sql \"<statement>\"", ErrInvalidArgument)
		}
		if _, err := d.data.Share(ctx, e.Workspace, e.Environment, f); err != nil {
			return "", err
		}
		return d.data.Query(ctx, e.Workspace, service, db, arg)
	}
	return "", fmt.Errorf("%w: colony db %s", ErrInvalidArgument, action)
}

// reset copies the database of an environment again from the template of a scenario, its own by
// default, and migrates it to its worktree.
func (d *databases) reset(ctx context.Context, e Environment, f *colonyfile.File, scenario string, out io.Writer) (string, error) {
	if scenario == "" {
		scenario = e.ScenarioOf()
	}
	if _, ok := f.Database.Seed[scenario]; !ok {
		return "", fmt.Errorf("%w: no scenario %q of seed", ErrInvalidArgument, scenario)
	}
	db := services.Database(e.Name)
	if err := d.data.DropDatabase(ctx, e.Workspace, f.Database.Service, db); err != nil {
		return "", err
	}
	if err := d.records.SetData(e.Name, scenario); err != nil {
		return "", err
	}
	e.Scenario, e.Migrated = scenario, ""
	if _, err := d.data.Share(ctx, e.Workspace, e.Environment, f); err != nil {
		return "", err
	}
	if err := d.Migrate(ctx, e, f, out, true); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s copied again from the template %s\n", db, scenario), nil
}

func snapshotName(name string) bool {
	if name == "" || len(name) > 40 {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

// Fresh gives a run of a command with database: fresh a database of its own.
func (d *databases) Fresh(ctx context.Context, e Environment, f *colonyfile.File, command string, out io.Writer) (Environment, func(), error) {
	if f.Database == nil {
		return e, func() {}, nil
	}
	fresh := e
	fresh.Fresh = command
	service, db := f.Database.Service, services.DatabaseOf(fresh.Environment)
	// Its name is the command's: another run of it (asked again, or a step of check) waits for
	// this one to drop it, which would otherwise drop the copy of the other.
	release, err := d.turn(ctx, "fresh\x00"+e.Workspace+"\x00"+db, "the run of "+command+" before, on its database")
	if err != nil {
		return e, nil, err
	}
	// One a run ended too early may have left.
	if err := d.data.DropDatabase(ctx, e.Workspace, service, db); err != nil {
		release()
		return e, nil, err
	}
	var once sync.Once
	end := func() {
		once.Do(func() {
			defer release()
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.endWithin)
			defer cancel()
			if err := d.data.DropDatabase(ctx, e.Workspace, service, db); err != nil {
				d.log.Warn().Err(err).Str("env", e.Name).Str("database", db).Msg("drop the database of a fresh run")
			}
		})
	}
	if err := d.step(ctx, Job{Env: fresh, File: f, Name: FreshMigratePrefix + command, Out: out}, f.Database.Migrate, true); err != nil {
		end()
		return e, nil, err
	}
	return fresh, end, nil
}

// Code is the exit code an error of the databases stands for.
func Code(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrInvalidArgument), errors.Is(err, ErrNoDatabase),
		errors.Is(err, services.ErrChangedMigration), errors.Is(err, services.ErrNoSnapshot):
		return cli.ExitRefused
	case errors.Is(err, services.ErrStatementFailed), errors.Is(err, ErrSeed), errors.Is(err, services.ErrNoAccount):
		return cli.ExitFailed
	case errors.Is(err, context.DeadlineExceeded):
		return cli.ExitGaveUp
	default:
		return cli.ExitMachine
	}
}
