// Package run runs the commands of a colony.yaml in an environment: its variables resolved, with
// the environment of the user and the toolchains its repository pins, within a place of the queue
// of the Mac, in its worktree, with a timeout, its whole process group and what it marked stopped
// at the end, and its output kept in the logs of the environment. A command that succeeded is not
// run again on the same files: its success is given again (docs/commands.md).
package run

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/resultkey"
	"github.com/hubloo/colony/internal/results"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/internal/userenv"
	"github.com/hubloo/colony/internal/vars"
	"github.com/hubloo/colony/internal/worktree"
)

// Errors of a run.
var (
	ErrUnknownCommand = errors.New("UNKNOWN_COMMAND")
	ErrTimedOut       = errors.New("COMMAND_TIMED_OUT")
	// ErrReplaced (RUN_REPLACED, the code of the queue) ends a run its environment asked again,
	// whether it waited for its place or ran.
	ErrReplaced = queue.ErrReplaced
	// ErrArgsRequired is returned when a command declaring args: required is run without any.
	ErrArgsRequired = errors.New("ARGS_REQUIRED")
	// ErrInvalidEnvironment is returned for an environment Colony cannot run a command in.
	ErrInvalidEnvironment = errors.New("INVALID_ENVIRONMENT")
)

// DefaultTimeout is the timeout of a command that does not say.
const DefaultTimeout = 10 * time.Minute

// Names of the install of a repository as a command, of its migrations and seeds when they are
// commands, and of the commands of its cleanup.
const (
	Install       = "install"
	InstallUpdate = "install:update"
	Migrate       = "colony:migrate"
	// FreshMigratePrefix names, with its command, the migration of the database of a fresh run:
	// apart in the queue and in the logs from that of its environment and of the other commands.
	FreshMigratePrefix = Migrate + ":fresh:"
	SeedPrefix         = "colony:seed:"
	// OnStop and OnRemove prefix the commands of cleanup.on_stop and on_remove, by their index.
	OnStop   = "colony:on_stop:"
	OnRemove = "colony:on_remove:"
)

// Module provides the Runner.
var Module = fx.Module("run", fx.Provide(New))

// Results keeps the successes of the commands, by repository, command and key (results.Store).
type Results interface {
	// Get gives the success kept under a key, if any.
	Get(repo, name, key string) (results.Hit, bool)
	// Put keeps a success: what its run printed and how long it took.
	Put(repo, name, key string, log []byte, duration time.Duration) error
}

// Environment is where a command runs: the worktree of an environment, or base/ of a repository.
type Environment struct {
	Name string
	// Repo is the repository, owner/name.
	Repo string
	// Worktree is the folder the commands run in.
	Worktree string
	// Base is what check compares the worktree with, a ref of origin; the default branch of origin
	// when empty.
	Base string
	// Ports are the ports of the block of the environment, by name.
	Ports map[string]int
	// Trusted is base/, whose install and builds the environments are given: its commands read and
	// write caches of their own, which no environment reaches.
	Trusted bool
	// BaseHome is the home of the tools of base/ of the repository, whose dependencies of Gradle
	// an environment reads first; none when empty.
	BaseHome string
	// Fresh names the command whose run reaches a database of its own (database: fresh): the
	// values of its commands and processes name that database. Empty for the environment's own.
	Fresh string
	// Template is the name a template of a database is built under on base/: the values of its
	// migrations and seeds name the database of that template. Empty otherwise.
	Template string
}

// Runner runs the commands of the environments of a Mac.
type Runner struct {
	Queue *queue.Queue
	Paths machine.Paths
	// Environ is the environment of the user every command starts from.
	Environ userenv.Environment
	// Toolchains finds the toolchains a repository pins, as the commands run them.
	Toolchains toolchain.Toolchains
	// Confinement wraps every command.
	Confinement confinement.Confinement
	// Files reads the files of the worktrees: the key of the results, the tracked files a run of
	// Colony's own changed.
	Files worktree.Files
	// Strays finds what a run left out of its process group.
	Strays Strays
	// Results keeps the successes of the commands; nil keeps none.
	Results Results
	// Cloner clones the outputs base/ built into the worktrees of the environments asking the same
	// key, and keeps those of base/; nil reuses and keeps none.
	Cloner cloner.Cloner
	// Secret keys the fingerprints of the variables a caller passes, in the key of the results; a
	// command passed variables is not cached without it.
	Secret resultkey.Secret
	// Values gives what the ports and env.* do not: services, generated values. nil gives none.
	Values func(ctx context.Context, env Environment, f *colonyfile.File) (vars.Values, error)
	// Changed lists the files of a worktree changed since its base, deleted ones included; nil
	// changes nothing.
	Changed func(ctx context.Context, env Environment) ([]string, error)
	// AtBase reads a file of a worktree as its base has it, nil when the base has none: check
	// compares the colony.yaml of the worktree with it. nil reads nothing: every step runs when
	// colony.yaml changed.
	AtBase func(ctx context.Context, env Environment, path string) ([]byte, error)
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Track follows each command a run asks for, from its ask for a place to its end, the run named
	// id (Job.ID); nil follows none.
	Track func(id string, env Environment, name string, c colonyfile.Command) Tracker
	// Fresh gives the run of a command with database: fresh a database of its own: the environment
	// the run is made in, whose values reach that database (Environment.Fresh), and the end of the
	// run, which gives it back, the run ending well or not. nil runs it on the database of its
	// environment.
	Fresh func(ctx context.Context, env Environment, f *colonyfile.File, name string, out io.Writer) (Environment, func(), error)

	// worktrees gives the runs that change the tracked files of a worktree on Colony's behalf their
	// turn in it, one at a time (holdWorktree); setups the setups of an environment (SetUp).
	worktreesMu sync.Mutex
	worktrees   map[string]*worktreeTurn
	setupsMu    sync.Mutex
	setups      map[string]*worktreeTurn
	// active counts the runs of each environment (Busy).
	activeMu sync.Mutex
	active   map[string]*activity
	// found keeps the toolchains found for a worktree a short while (toolchainsFresh).
	foundMu sync.Mutex
	found   map[[sha256.Size]byte]foundToolchains
}

// Params are what New is given.
type Params struct {
	fx.In
	Queue       *queue.Queue
	Paths       machine.Paths
	Environ     userenv.Environment
	Toolchains  toolchain.Toolchains
	Confinement confinement.Confinement
	Files       worktree.Files
	Strays      Strays
	Cloner      cloner.Cloner
	Results     Results          `optional:"true"`
	Secret      resultkey.Secret `optional:"true"`
}

// New returns the Runner of the Mac; the service gives it the values, the changed files and the
// base of the environments it knows.
func New(p Params) *Runner {
	return &Runner{
		Queue: p.Queue, Paths: p.Paths, Environ: p.Environ, Toolchains: p.Toolchains,
		Confinement: p.Confinement, Files: p.Files, Strays: p.Strays, Cloner: p.Cloner, Results: p.Results,
		Secret: p.Secret,
	}
}

// Job is a command to run in an environment.
type Job struct {
	// ID names the run this job is part of: the places and the events of its commands carry it; one
	// is made for each command when empty (Track).
	ID   string
	Env  Environment
	File *colonyfile.File
	// FileData is the content of the colony.yaml of File, part of the key of its results; nil
	// keeps none.
	FileData []byte
	Name     string
	Args     []string
	// Passed are the values of the variables the caller passes, by name: those its colony.yaml
	// names for the command reach it, in memory alone.
	Passed Passed
	// NoCache runs the command even when the same files passed already.
	NoCache bool
	// Out receives the output as it comes, and the messages of Colony.
	Out io.Writer
	// Priority replaces the priority of the command in the queue (Low for base/); zero keeps it.
	Priority queue.Priority
	// Environ are variables given to the command besides those of colony.yaml.
	Environ []string
	// Keep leaves in the tracked files of the worktree what a run of Colony's own writes there: a
	// migration asked for by name. Otherwise its changes there are put back.
	Keep bool
	// Publish keeps what its builds make for the environments of the repository: base/ alone,
	// built by Colony from the default branch, never a worktree an agent writes.
	Publish bool
	// changed are the files a step of check is given (${changed.files}), nil when not computed.
	changed []string
}

// Passed are the values of the variables a caller passes, by name. They never print.
type Passed map[string]string

// String names how many variables are passed, never a value.
func (p Passed) String() string { return fmt.Sprintf("[%d passed variables]", len(p)) }

// GoString hides the values from %#v.
func (p Passed) GoString() string { return p.String() }

// foundToolchains are the toolchains found for a worktree: the versions, what they add to the
// environment of a command, and when.
type foundToolchains struct {
	versions map[string]string
	extra    []string
	at       time.Time
}

// toolchainsFresh is how long the toolchains found for a worktree serve its next commands: the
// steps of check, and a command asked again, ask none of them again. A toolchain changed on the
// Mac is found within it.
const toolchainsFresh = 10 * time.Second

// perRun are the variables of the environment of a command that are the run's alone, never what
// its toolchains depend on.
var perRun = []string{"SCCACHE_SERVER_UDS", "SCCACHE_SERVER_PORT"}

// Result is how a run ended.
type Result struct {
	Name string
	// Cached says the result is the one of an earlier run on the same files, which Duration took,
	// At; the command did not run again.
	Cached   bool      `json:"cached,omitempty"`
	At       time.Time `json:"at,omitzero"`
	ExitCode int
	Duration time.Duration
	Waited   time.Duration
	Log      string
	// Started says the command started: one refused before has no result.
	Started bool `json:"started"`
}

// Run runs a command, or each step of a list (check) until one fails.
func (r *Runner) Run(ctx context.Context, job Job) ([]Result, error) {
	defer r.enter(job.Env.Name)()
	if target, ok := strings.CutPrefix(job.Name, BuildPrefix); ok {
		prio := queue.Normal
		if job.Priority != 0 {
			prio = job.Priority
		}
		res, err := r.Build(ctx, job, target, prio)
		return ran(nil, res), err
	}
	c, ok := lookup(job.File, job.Name)
	if !ok {
		return nil, fmt.Errorf("%w: %s; this repository has %s", ErrUnknownCommand, job.Name, strings.Join(names(job.File), ", "))
	}
	if len(c.Steps) == 0 {
		if c.Args == "required" && len(job.Args) == 0 {
			return nil, fmt.Errorf("%w: name what %s runs (%s -- <what>): it never runs whole", ErrArgsRequired, job.Name, Invocation(job.Name))
		}
		prio := priority(job.Name)
		if job.Priority != 0 {
			prio = job.Priority
		}
		results, ok, err := r.requiredBuilds(ctx, job, c, prio)
		if !ok || err != nil {
			return results, err
		}
		res, err := r.command(ctx, job, c, prio)
		return ran(results, res), err
	}
	var changed []string
	if needsChanged(job.File, c.Steps) {
		files, err := r.changedFiles(ctx, job)
		if err != nil {
			return nil, err
		}
		changed = files
	}
	// A change of colony.yaml runs the steps it changed the conditions of, whatever their files:
	// one passing before the change may fail after it.
	var before *colonyfile.File
	reconfigured := slices.Contains(changed, colonyfile.FileName)
	if reconfigured {
		before = r.fileAtBase(ctx, job)
	}
	var results []Result
	for _, step := range c.Steps {
		sc, ok := lookup(job.File, step.Do)
		_, isTarget := job.File.Target(step.Do)
		if !ok && !isTarget {
			return results, fmt.Errorf("%w: %s, a step of %s", ErrUnknownCommand, step.Do, job.Name)
		}
		files := matching(changed, step.When, step.Unless)
		checks := files
		given := changed != nil && strings.Contains(sc.Run, "${changed.files}")
		if given {
			// A step given the changed files checks those still in the worktree: one deleted is no
			// file to give it, though it calls for the steps it matches.
			checks = present(job.Env.Worktree, files)
		}
		if (len(step.When) > 0 || given) && len(checks) == 0 {
			forced := reconfigured && !strings.Contains(sc.Run, "${changed.") &&
				(before == nil || !colonyfile.RunsAlike(before, job.File, step.Do))
			if !forced {
				if job.Out != nil {
					_, _ = fmt.Fprintf(job.Out, "%s: skipped, nothing it checks changed\n", step.Do)
				}
				continue
			}
			if job.Out != nil {
				_, _ = fmt.Fprintf(job.Out, "%s: runs, %s changed what it runs with\n", step.Do, colonyfile.FileName)
			}
		}
		stepJob := job
		stepJob.Name, stepJob.Args = step.Do, nil
		if changed != nil {
			stepJob.changed = files
		}
		if !ok {
			res, err := r.Build(ctx, stepJob, step.Do, queue.Gate)
			results = ran(results, res)
			if err != nil || res.ExitCode != 0 {
				return results, err
			}
			continue
		}
		built, ok, err := r.requiredBuilds(ctx, stepJob, sc, queue.Gate)
		results = append(results, built...)
		if !ok || err != nil {
			return results, err
		}
		res, err := r.command(ctx, stepJob, sc, queue.Gate)
		results = ran(results, res)
		if err != nil || res.ExitCode != 0 {
			return results, err
		}
	}
	return results, nil
}

// command runs a single command, a step of check included, on a database of its own when it asks
// for one (database: fresh). The database is made before the command asks for its place: the
// migration it runs takes a place of its own, which a command holding one would wait for.
func (r *Runner) command(ctx context.Context, job Job, c colonyfile.Command, prio queue.Priority) (Result, error) {
	if c.Database != colonyfile.FreshDatabase || r.Fresh == nil {
		return r.one(ctx, job, c, prio)
	}
	env, end, err := r.Fresh(ctx, job.Env, job.File, job.Name, job.Out)
	if err != nil {
		return Result{Name: job.Name}, fmt.Errorf("%s: its database: %w", job.Name, err)
	}
	defer end()
	job.Env = env
	return r.one(ctx, job, c, prio)
}

// ran adds a result to the list when its command started; one that never started has none.
func ran(results []Result, res Result) []Result {
	if !res.Started {
		return results
	}
	return append(results, res)
}

// needsChanged says whether a step of check has a condition or is given the changed files: only
// then are they listed.
func needsChanged(f *colonyfile.File, steps []colonyfile.CheckStep) bool {
	for _, step := range steps {
		if len(step.When) > 0 {
			return true
		}
		if c, ok := lookup(f, step.Do); ok && strings.Contains(c.Run, "${changed.") {
			return true
		}
	}
	return false
}

// changedFiles lists the files the environment changed since its base, when the runner knows.
func (r *Runner) changedFiles(ctx context.Context, job Job) ([]string, error) {
	if r.Changed == nil {
		return []string{}, nil
	}
	return r.Changed(ctx, job.Env)
}

// fileAtBase is the colony.yaml of the base of the environment; nil when the runner cannot read
// it, or the base has none or one it cannot parse.
func (r *Runner) fileAtBase(ctx context.Context, job Job) *colonyfile.File {
	if r.AtBase == nil {
		return nil
	}
	data, err := r.AtBase(ctx, job.Env, colonyfile.FileName)
	if err != nil || data == nil {
		return nil
	}
	f, err := colonyfile.Parse(data)
	if err != nil {
		return nil
	}
	return f
}

// matching keeps the files matching one of when (all of them without when) and none of unless.
func matching(files, when, unless []string) []string {
	kept := []string{}
	for _, f := range files {
		if len(when) > 0 && !matchesAny(f, when) {
			continue
		}
		if matchesAny(f, unless) {
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

func matchesAny(file string, patterns []string) bool {
	for _, p := range patterns {
		if ok, _ := doublestar.Match(p, file); ok {
			return true
		}
	}
	return false
}

// present keeps the files of the worktree dir still there.
func present(dir string, files []string) []string {
	kept := []string{}
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			kept = append(kept, f)
		}
	}
	return kept
}

// changedValues gives ${changed.files}, the files still in the worktree dir, each quoted for the
// shell, and ${changed.dirs}, the folders still there of every file changed, deleted ones
// included (./dir, once each).
func changedValues(dir string, files []string) vars.Values {
	var quoted, dirs []string
	for _, f := range present(dir, files) {
		quoted = append(quoted, "'"+strings.ReplaceAll(f, "'", `'\''`)+"'")
	}
	for _, f := range files {
		folder := filepath.Dir(f)
		d := "./" + folder
		if d == "./." {
			d = "."
		}
		if info, err := os.Stat(filepath.Join(dir, folder)); err == nil && info.IsDir() && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return vars.Values{"changed.files": strings.Join(quoted, " "), "changed.dirs": strings.Join(dirs, " ")}
}

func priority(name string) queue.Priority {
	if name == "check" {
		return queue.Gate
	}
	return queue.Normal
}

func lookup(f *colonyfile.File, name string) (colonyfile.Command, bool) {
	if (name == Install || name == InstallUpdate) && f.Install != nil {
		return f.Install.Command(name == InstallUpdate), true
	}
	if d := f.Database; d != nil {
		if (name == Migrate || strings.HasPrefix(name, FreshMigratePrefix)) && d.Migrate.Run != "" {
			return colonyfile.Command{Run: d.Migrate.Run, CPU: 1, Memory: 1 << 30, Timeout: colonyfile.Duration(10 * time.Minute)}, true
		}
		if scenario, ok := strings.CutPrefix(name, SeedPrefix); ok && d.Seed[scenario].Run != "" {
			return colonyfile.Command{Run: d.Seed[scenario].Run, CPU: 1, Memory: 1 << 30, Timeout: colonyfile.Duration(20 * time.Minute)}, true
		}
	}
	if f.Cleanup != nil {
		for prefix, lines := range map[string][]string{OnStop: f.Cleanup.OnStop, OnRemove: f.Cleanup.OnRemove} {
			if i, ok := strings.CutPrefix(name, prefix); ok {
				if n, err := strconv.Atoi(i); err == nil && n >= 0 && n < len(lines) {
					// A command of the repository on the way out: bounded, never blocking.
					return colonyfile.Command{Run: lines[n], CPU: 1, Memory: 1 << 30, Timeout: colonyfile.Duration(2 * time.Minute)}, true
				}
			}
		}
	}
	if c, ok := targetCommand(f, name); ok {
		return c, true
	}
	if c, ok := f.Commands[name]; ok {
		return c, true
	}
	c, ok := f.Extra[name]
	return c, ok
}

// Invocation is the colony command that runs the command name of a job: a word of the vocabulary
// by its name (colony test), the install and a target by theirs, any other through colony run.
func Invocation(name string) string {
	switch {
	case slices.Contains(colonyfile.Vocabulary, name), name == Install:
		return "colony " + name
	case name == InstallUpdate:
		return "colony install --update"
	case strings.HasPrefix(name, BuildPrefix):
		return "colony build " + strings.TrimPrefix(name, BuildPrefix)
	}
	return "colony run " + name
}

func names(f *colonyfile.File) []string {
	return slices.Sorted(func(yield func(string) bool) {
		for name := range maps.Keys(f.Commands) {
			if !yield(name) {
				return
			}
		}
		for name := range maps.Keys(f.Extra) {
			if !yield(name) {
				return
			}
		}
	})
}

// folders are the folders of the root a run of an environment uses.
type folders struct {
	// logs holds its logs; cache is the cache of its repository, rootCache the caches of the tools.
	logs, cache, rootCache string
	// home is the home of its tools, shims the folder of the shims of the tools of Apple.
	home, shims string
}

// folders gives the folders of a run of an environment of the repository owner/name, base/
// writing caches of its own.
func (r *Runner) folders(env Environment) (folders, error) {
	owner, name, ok := strings.Cut(env.Repo, "/")
	if !ok {
		return folders{}, fmt.Errorf("%w: %s: the repository %q is not owner/name", ErrInvalidEnvironment, env.Name, env.Repo)
	}
	if env.Worktree == "" {
		return folders{}, fmt.Errorf("%w: %s has no worktree", ErrInvalidEnvironment, env.Name)
	}
	repo, err := r.Paths.Repo(owner, name)
	if err != nil {
		return folders{}, fmt.Errorf("%w: %s: %w", ErrInvalidEnvironment, env.Name, err)
	}
	f := folders{cache: repo.Cache(), rootCache: r.Paths.Cache()}
	if env.Trusted {
		// What the environments wrote never reaches what base/ gives them.
		f.cache, f.rootCache = repo.TrustedCache(), r.Paths.TrustedCache()
	}
	if f.logs, err = repo.Logs(env.Name); err != nil {
		return folders{}, fmt.Errorf("%w: %w", ErrInvalidEnvironment, err)
	}
	if f.home, err = repo.Home(env.Name); err != nil {
		return folders{}, fmt.Errorf("%w: %w", ErrInvalidEnvironment, err)
	}
	if f.shims, err = r.Paths.Shims(owner, name, env.Name); err != nil {
		return folders{}, fmt.Errorf("%w: %w", ErrInvalidEnvironment, err)
	}
	return f, nil
}

func (r *Runner) values(ctx context.Context, job Job, c colonyfile.Command) (vars.Values, error) {
	base := job.Env.Base
	if base == "" {
		base = "refs/remotes/origin/HEAD"
	}
	v := vars.Values{
		"env.name": job.Env.Name,
		"env.path": job.Env.Worktree,
		"env.base": base,
		"cpu":      strconv.Itoa(max(1, int(c.CPU))),
	}
	if target, ok := strings.CutPrefix(job.Name, buildRun); ok {
		if t, ok := job.File.Target(target); ok {
			v["output"] = t.Output
		}
	}
	for name, port := range job.Env.Ports {
		v["ports."+name] = strconv.Itoa(port)
	}
	if job.changed == nil && strings.Contains(c.Run, "${changed.") {
		files, err := r.changedFiles(ctx, job)
		if err != nil {
			return nil, err
		}
		job.changed = files
	}
	if job.changed != nil {
		v = v.With(changedValues(job.Env.Worktree, job.changed))
	}
	if r.Values != nil {
		more, err := r.Values(ctx, job.Env, job.File)
		if err != nil {
			return nil, err
		}
		v = v.With(more)
	}
	return v, nil
}

// Prepared is a line ready to run in an environment: resolved, with its environment, its folder,
// its log, and the toolchains it runs on.
type Prepared struct {
	Line    string
	Environ []string
	Dir     string
	Log     string
	Repo    string
	CPU     string
	// Toolchains are the versions of the toolchains it runs on, as they are found.
	Toolchains map[string]string
	// release removes what was made for this run alone (the folder of the socket of sccache).
	release func()
}

// Release removes what was made for the run of the line alone, once it ended.
func (p Prepared) Release() {
	if p.release != nil {
		p.release()
	}
}

// Prepare resolves a line of an environment (a command, a process) and the environment it runs
// with, and makes the folder of its log, named after name. The caller releases it once the line
// ended.
func (r *Runner) Prepare(ctx context.Context, env Environment, f *colonyfile.File, name string, c colonyfile.Command) (Prepared, error) {
	job := Job{Env: env, File: f, Name: name}
	return r.prepare(ctx, job, c)
}

func (r *Runner) prepare(ctx context.Context, job Job, c colonyfile.Command) (Prepared, error) {
	dirs, err := r.folders(job.Env)
	if err != nil {
		return Prepared{}, err
	}
	values, err := r.values(ctx, job, c)
	if err != nil {
		return Prepared{}, err
	}
	line, err := values.Resolve(c.Run)
	if err != nil {
		return Prepared{}, fmt.Errorf("%s: %w", job.Name, err)
	}
	resolve := values.Env
	if job.Env.Trusted {
		resolve = values.EnvKnown
	}
	fileEnviron, err := resolve(job.File.EnvOf(c))
	if err != nil {
		return Prepared{}, err
	}
	logs, cache, rootCache, home := dirs.logs, dirs.cache, dirs.rootCache, dirs.home
	// What a tool keeps in a home is kept in the home of the environment, its own alone: what holds
	// a token (Expo, Maestro) and what holds a configuration (Gradle, cargo, the tools of Apple),
	// which no environment writes for another. The caches of the last ones, keyed by what they
	// hold, are links to the cache of the root, shared by every environment, base/ apart.
	expoHome, maestroHome := filepath.Join(home, "expo"), filepath.Join(home, "maestro")
	for _, dir := range []string{logs, cache, rootCache, expoHome, maestroHome} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return Prepared{}, fmt.Errorf("logs and caches: %w", err)
		}
	}
	homes := map[string]map[string]string{
		"apple": {"Library/Caches/org.swift.swiftpm": filepath.Join(rootCache, "swiftpm")},
		"cargo": {"registry": filepath.Join(rootCache, "cargo", "registry"), "git": filepath.Join(rootCache, "cargo", "git")},
		// Gradle refuses caches/ as a link (its keystore there), and compiles its scripts in Kotlin
		// without the classes of a dependency under caches/modules-2 as a link: the dependencies
		// are the environment's own, read first from those base/ downloaded (GRADLE_RO_DEP_CACHE).
		// Its build cache and its distributions are shared.
		"gradle": {
			"caches/build-cache-1": filepath.Join(rootCache, "gradle", "build-cache-1"),
			"wrapper/dists":        filepath.Join(rootCache, "gradle", "dists"),
		},
	}
	for tool, links := range homes {
		if err := toolHome(home, tool, links); err != nil {
			return Prepared{}, err
		}
	}
	// Written by Colony under the tools, which the commands read and never write.
	sandboxed := r.Confinement.Sandboxed()
	shims, err := appleShims(dirs.shims, filepath.Join(home, "apple"), sandboxed)
	if err != nil {
		return Prepared{}, err
	}
	xcconfig := filepath.Join(r.Paths.Tools(), "xcode", filepath.Base(rootCache)+".xcconfig")
	if err := writeAside(xcconfig, XcodeSettings(filepath.Join(rootCache, "xcode-cas"), sandboxed)); err != nil {
		return Prepared{}, err
	}
	// The environment of the user, the caches of the tools moved to the cache of the root, before
	// what the repository declares.
	environ := withPathFirst(append(slices.Clone(r.Environ.Environ(ctx)), CacheEnv(rootCache)...), shims)
	release := func() {}
	if _, rust := job.File.Toolchain["rust"]; rust {
		var more []string
		if more, release, err = sccache(ctx, environ, rootCache, job.Env.Worktree, r.Paths.Temp(), job.Env.Trusted); err != nil {
			return Prepared{}, err
		}
		environ = append(environ, more...)
	}
	// No command has a terminal: pnpm runs in its own mode of CI (the other tools read CI), which
	// purges a node_modules it must install again without asking, as the one cloned from base/,
	// installed from the store of base/. Its lockfile stays free to change unless the install
	// freezes it. pnpm 10 reads its confirmModulesPurge from no variable nor .npmrc.
	environ = append(environ, "npm_config_ci=true", "npm_config_frozen_lockfile=false")
	if job.Env.Trusted {
		// base/ reaches no cache of the home: the pods of React Native download their binaries
		// for it alone.
		environ = append(environ, "RCT_SKIP_CACHES=1")
	} else if ro := filepath.Join(job.Env.BaseHome, "gradle", "caches"); job.Env.BaseHome != "" && exists(filepath.Join(ro, "modules-2")) {
		environ = append(environ, "GRADLE_RO_DEP_CACHE="+ro)
	}
	environ = withTrimpath(append(environ, fileEnviron...))
	// A variable the command passes is the caller's alone: one the user's environment has too
	// never reaches a caller that passes none, whose result would be keyed without it.
	passed := job.File.PassOf(c)
	environ = slices.DeleteFunc(environ, func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return slices.Contains(passed, key)
	})
	for _, variable := range passed {
		if value, ok := job.Passed[variable]; ok {
			environ = append(environ, variable+"="+value)
		}
	}
	environ = append(append(environ,
		"COLONY_ENV="+job.Env.Name, "COLONY_CPU="+values["cpu"],
		// The cache of the repository, shared by its environments and written by their commands.
		"COLONY_CACHE="+cache, "XCODE_XCCONFIG_FILE="+xcconfig,
		"GRADLE_USER_HOME="+filepath.Join(home, "gradle"), "CARGO_HOME="+filepath.Join(home, "cargo"),
		// The Android tools keep their settings and keys (the debug keystore) in a home of their own.
		"ANDROID_USER_HOME="+filepath.Join(home, "android"),
		// ccache keys a compilation with the paths of the worktree relative, its folder out of the
		// key of what has debug information: the worktrees share it.
		"CCACHE_BASEDIR="+job.Env.Worktree, "CCACHE_NOHASHDIR=true",
		"__UNSAFE_EXPO_HOME_DIRECTORY="+expoHome, "EXPO_NO_TELEMETRY=1",
		"MAESTRO_OPTS=-Duser.home="+maestroHome, "MAESTRO_CLI_NO_ANALYTICS=1", "MAESTRO_DISABLE_UPDATE_CHECK=1",
		"MAESTRO_CLI_ANALYSIS_NOTIFICATION_DISABLED=true"), job.Environ...)
	found, err := r.toolchains(ctx, job, c, environ)
	if err != nil {
		release()
		return Prepared{}, err
	}
	return Prepared{
		Line:       line,
		Environ:    found.Environ,
		Dir:        job.Env.Worktree,
		Log:        filepath.Join(logs, strings.ReplaceAll(job.Name, ":", "-")+".log"),
		Repo:       job.Env.Repo,
		CPU:        values["cpu"],
		Toolchains: found.Versions,
		release:    release,
	}, nil
}

// toolchains finds the toolchains the repository pins for a command run with environ in its
// worktree, those found for the same worktree, toolchains and environment a moment ago kept: the
// variables of the run alone (its socket, the values its caller passes) are none of it.
func (r *Runner) toolchains(ctx context.Context, job Job, c colonyfile.Command, environ []string) (toolchain.Found, error) {
	h := sha256.New()
	write := func(parts ...string) {
		for _, part := range parts {
			_, _ = fmt.Fprintf(h, "%d:%s\n", len(part), part)
		}
	}
	write(job.Env.Worktree)
	for _, name := range slices.Sorted(maps.Keys(job.File.Toolchain)) {
		write(name, job.File.Toolchain[name])
	}
	write("--")
	passed := job.File.PassOf(c)
	for _, kv := range environ {
		if key, _, _ := strings.Cut(kv, "="); !slices.Contains(perRun, key) && !slices.Contains(passed, key) {
			write(kv)
		}
	}
	var memo [sha256.Size]byte
	h.Sum(memo[:0])
	now := r.now()
	r.foundMu.Lock()
	kept, ok := r.found[memo]
	r.foundMu.Unlock()
	if ok && now.Sub(kept.at) < toolchainsFresh {
		return toolchain.Found{Environ: append(slices.Clone(environ), kept.extra...), Versions: maps.Clone(kept.versions)}, nil
	}
	found, err := r.Toolchains.Find(ctx, job.Env.Worktree, job.File.Toolchain, environ)
	if err != nil {
		return toolchain.Found{}, fmt.Errorf("%s: %w", job.Name, err)
	}
	// What the toolchains add to the environment (DEVELOPER_DIR), which a later command gets over
	// its own.
	var extra []string
	for _, kv := range found.Environ {
		if !slices.Contains(environ, kv) {
			extra = append(extra, kv)
		}
	}
	r.foundMu.Lock()
	defer r.foundMu.Unlock()
	if r.found == nil {
		r.found = map[[sha256.Size]byte]foundToolchains{}
	}
	for key, old := range r.found {
		if now.Sub(old.at) >= toolchainsFresh {
			delete(r.found, key)
		}
	}
	r.found[memo] = foundToolchains{versions: maps.Clone(found.Versions), extra: extra, at: now}
	return found, nil
}

func (r *Runner) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// Tracker follows a command of a run, for those who watch the runs of the Mac: told when it asks
// for its place, when it gets it, and how it ended. A command given its success again from the
// cache of results is told its end alone. A func left nil is told nothing.
type Tracker struct {
	// ID names the run in the queue (queue.Run.ID).
	ID string
	// Queued tells that the command asks for its place.
	Queued func()
	// Started tells that the command got its place.
	Started func()
	// Ended tells how the command ended: its result, and what stopped it, if anything.
	Ended func(res Result, err error)
}

func (t Tracker) queued() {
	if t.Queued != nil {
		t.Queued()
	}
}

func (t Tracker) started() {
	if t.Started != nil {
		t.Started()
	}
}

func (t Tracker) ended(res Result, err error) {
	if t.Ended != nil {
		t.Ended(res, err)
	}
}

func (r *Runner) track(job Job, c colonyfile.Command) Tracker {
	if r.Track == nil {
		return Tracker{ID: job.ID}
	}
	return r.Track(job.ID, job.Env, job.Name, c)
}

// one runs a single command.
func (r *Runner) one(ctx context.Context, job Job, c colonyfile.Command, prio queue.Priority) (res Result, err error) {
	p, err := r.prepare(ctx, job, c)
	if err != nil {
		return Result{}, err
	}
	defer p.Release()
	track := r.track(job, c)
	// Its place is given back before its end is told: a watcher reading the queue then finds it
	// gone.
	defer func() { track.ended(res, err) }()
	res = Result{Name: job.Name, Log: p.Log}
	cached := r.cached(job, c)
	if cached {
		// A success kept for these files is given at once, without a place: ten agents asking the
		// same lint never wait behind the builds of the Mac for it.
		if hit, ok := r.lookupKey(p, job, r.resultKey(ctx, job, c, p)); ok {
			return r.replay(res, p, job, hit)
		}
	}

	track.queued()
	asked := r.now()
	lease, err := r.Queue.Acquire(ctx, queue.Run{
		ID: track.ID, Env: job.Env.Name, Repo: p.Repo, Name: job.Name,
		CPU: c.CPU, Memory: c.Memory, Concurrency: c.Concurrency, Priority: prio,
	})
	if err != nil {
		return res, fmt.Errorf("%s: %w", job.Name, err)
	}
	track.started()
	defer lease.Release()
	var untouched func(ctx context.Context)
	if ownRun(job.Name) || job.Name == InstallUpdate {
		free, err := r.holdWorktree(ctx, lease, p.Dir)
		if err != nil {
			return res, err
		}
		defer free()
		if ownRun(job.Name) && !job.Keep {
			untouched = r.leaveTracked(ctx, job, p)
		}
	}
	res.Waited = r.now().Sub(asked)
	// The key of the files it runs on, which may have changed while it waited: computed again once
	// it has its place (a success kept meanwhile is given then), and once more when it ended, its
	// success kept only when they did not change while it ran.
	key := ""
	if cached {
		key = r.resultKey(ctx, job, c, p)
		if hit, ok := r.lookupKey(p, job, key); ok {
			return r.replay(res, p, job, hit)
		}
	}

	timeout := time.Duration(c.Timeout)
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	started := r.now()
	res.Started = true
	code, err := r.exec(ctx, lease, execution{
		scope:   confinement.Scope{Env: job.Env.Name, Repo: job.Env.Repo, Worktree: p.Dir, Trusted: job.Env.Trusted},
		dir:     p.Dir,
		line:    withArgs(p.Line, job.Args),
		args:    positional(p.Line, job.Args),
		environ: p.Environ,
		log:     p.Log,
		out:     job.Out,
		timeout: timeout,
	})
	res.ExitCode, res.Duration = code, r.now().Sub(started)
	if untouched != nil {
		// A run stopped or timed out still gives its files back.
		untouched(context.WithoutCancel(ctx))
	}
	if err == nil && code == 0 && key != "" {
		r.keep(ctx, job, c, p, key, res.Duration)
	}
	return res, err
}

// cached says whether the successes of a command are kept: not those of Colony itself (install,
// migrations, seeds, cleanup), of a command off the cache or asked without it, nor of one passed
// variables without a secret to fingerprint them.
func (r *Runner) cached(job Job, c colonyfile.Command) bool {
	// A command reaching a dependency reads what runs, as one naming processes does.
	if r.Results == nil || job.NoCache || !c.Cached() || job.File.ReachesDependencies(c) || job.FileData == nil ||
		strings.HasPrefix(job.Name, "colony:") || job.Name == Install || job.Name == InstallUpdate {
		return false
	}
	return len(job.File.PassOf(c)) == 0 || !r.Secret.IsZero()
}

// resultKey is the key of the results of a command on the files of its worktree now; empty when
// they cannot be read, or a submodule has changes of its own, which keeps the success.
func (r *Runner) resultKey(ctx context.Context, job Job, c colonyfile.Command, p Prepared) string {
	in := resultkey.Input{
		File: job.FileData, Name: job.Name, Args: job.Args, Toolchains: p.Toolchains,
		Passed: r.Secret.Passed(job.File.PassOf(c), job.Passed), Trusted: job.Env.Trusted,
	}
	// A command given the changed files checks those: another set is another result.
	if job.changed != nil || strings.Contains(c.Run, "${changed.") {
		// A step of check is given those its when matches; a command alone, every one.
		changed := job.changed
		if changed == nil {
			all, err := r.changedFiles(ctx, job)
			if err != nil {
				return ""
			}
			changed = all
		}
		in.Extra = append(in.Extra, "changed="+strings.Join(changed, "\x00"))
	}
	files, err := r.Files.Contents(ctx, p.Dir)
	if err != nil {
		return ""
	}
	var match func(string) bool
	if len(c.Inputs) > 0 {
		match = func(path string) bool { return path == colonyfile.FileName || matchesAny(path, c.Inputs) }
	}
	return resultkey.Key(in, files, match)
}

func (r *Runner) lookupKey(p Prepared, job Job, key string) (results.Hit, bool) {
	if key == "" {
		return results.Hit{}, false
	}
	return r.Results.Get(p.Repo, job.Name, key)
}

// keep keeps the success of a run under the key of the files it started on, when its worktree
// still has them: a file changed while it ran may be one it never read in its new content.
func (r *Runner) keep(ctx context.Context, job Job, c colonyfile.Command, p Prepared, key string, took time.Duration) {
	if r.resultKey(ctx, job, c, p) != key {
		note := "[colony: not kept in the cache of results: files changed while it ran]\n"
		if job.Out != nil {
			_, _ = io.WriteString(job.Out, note)
		}
		if log, err := os.OpenFile(p.Log, os.O_APPEND|os.O_WRONLY, 0); err == nil { //nolint:gosec // the log the command just wrote
			_, _ = log.WriteString(note)
			_ = log.Close()
		}
		return
	}
	if log, err := os.ReadFile(p.Log); err == nil { //nolint:gosec // the log the command just wrote
		_ = r.Results.Put(p.Repo, job.Name, key, log, took)
	}
}

// replay gives a success kept: its output to the log of the command and to whoever follows it.
func (r *Runner) replay(res Result, p Prepared, job Job, hit results.Hit) (Result, error) {
	note := fmt.Sprintf("[colony: the same files passed %s ago in %.1fs: its output follows, the command did not run again (--no-cache runs it)]\n",
		r.now().Sub(hit.At).Round(time.Second), hit.Duration.Seconds())
	if err := os.WriteFile(p.Log, append([]byte(note), hit.Log...), 0o600); err != nil {
		return res, fmt.Errorf("log: %w", err)
	}
	if job.Out != nil {
		_, _ = io.WriteString(job.Out, note)
		_, _ = job.Out.Write(hit.Log)
	}
	res.Started, res.Cached, res.At, res.Duration = true, true, hit.At, hit.Duration
	return res, nil
}

var positionalRef = regexp.MustCompile(`\$[@*1-9]|\$\{[@*1-9]`)

// positional are the arguments a line names itself ("$1", "$@"): it gets them as its
// parameters, not appended.
func positional(line string, args []string) []string {
	if positionalRef.MatchString(line) {
		return args
	}
	return nil
}

// withArgs appends the arguments of the caller to the line, each quoted for the shell, unless
// the line names them itself.
func withArgs(line string, args []string) string {
	if positionalRef.MatchString(line) {
		return line
	}
	var b strings.Builder
	b.WriteString(line)
	for _, a := range args {
		b.WriteString(" '" + strings.ReplaceAll(a, "'", `'\''`) + "'")
	}
	return b.String()
}

type execution struct {
	scope   confinement.Scope
	dir     string
	line    string
	args    []string
	environ []string
	log     string
	out     io.Writer
	timeout time.Duration
}

// exec runs a line with bash in its own process group, wrapped by the confinement, and stops the
// whole group and the processes it marked when bash exits, it times out, is replaced or ctx ends:
// nothing it started outlives it, and a child keeping its output open never holds it.
func (r *Runner) exec(ctx context.Context, lease *queue.Lease, e execution) (int, error) {
	// The log is its owner's alone, as a success given again is: what a command prints may hold
	// what it was passed.
	logFile, err := os.OpenFile(e.log, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("log: %w", err)
	}
	defer func() { _ = logFile.Close() }()
	if err := logFile.Chmod(0o600); err != nil {
		return 0, fmt.Errorf("log: %w", err)
	}
	out := io.Writer(logFile)
	if e.out != nil {
		out = io.MultiWriter(logFile, e.out)
	}
	argv, err := r.Confinement.Wrap(ctx, e.scope, append([]string{"/bin/bash", "-c", e.line, "colony"}, e.args...))
	if err != nil {
		return 0, fmt.Errorf("confine: %w", err)
	}
	p, err := Start(argv, e.dir, e.environ, out, r.Strays)
	if err != nil {
		return 0, err
	}
	timer := time.NewTimer(e.timeout)
	defer timer.Stop()
	var stopped error
	select {
	case <-p.Exited():
	case <-timer.C:
		stopped = fmt.Errorf("%w after %s", ErrTimedOut, e.timeout)
	case <-lease.Done():
		stopped = ErrReplaced
	case <-ctx.Done():
		// Why it was stopped: the environment asked it again, the environment goes.
		stopped = fmt.Errorf("stopped: %w", context.Cause(ctx))
	}
	if stopped != nil {
		p.Stop(stopGrace)
		return -1, stopped
	}
	// Whatever the command left running goes with it: in its group, and out of it.
	p.End()
	return p.ExitCode()
}
