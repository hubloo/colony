package env

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/machine"
)

// Errors of the manager.
var (
	ErrUnknownRepo   = errors.New("UNKNOWN_REPOSITORY")
	ErrRepoExists    = errors.New("REPOSITORY_EXISTS")
	ErrInvalidBase   = errors.New("INVALID_BASE")
	ErrInvalidBranch = errors.New("INVALID_BRANCH")
	// ErrNotYetSupported refuses an environment whose colony.yaml names what a later version of
	// Colony brings (depends, processes…): it would be made without it.
	ErrNotYetSupported = errors.New(colonyfile.NotYetSupported)
	// ErrEnvBusy refuses to remove an environment still being made.
	ErrEnvBusy = errors.New("ENV_BUSY")
	// ErrUnsafePath refuses a folder of install.clone that leaves its worktree, or that a link on
	// its way would lead elsewhere: Colony removes and writes it.
	ErrUnsafePath = errors.New("UNSAFE_PATH")
	// ErrInvalidSource refuses an environment to start from that cannot be one: of another
	// repository, not ready, the new one itself, or asked with a base of its own.
	ErrInvalidSource = errors.New("INVALID_SOURCE")
	// ErrBranchCheckedOut refuses an environment on a branch another worktree has checked out.
	ErrBranchCheckedOut = errors.New("BRANCH_CHECKED_OUT")
)

// Runs is the engine that runs the commands of the environments, as removing one sees it.
type Runs interface {
	// Stop stops every run of an environment, running or waiting, and returns once none is left.
	Stop(ctx context.Context, env string) error
	// OnRemove runs the commands of cleanup.on_remove of an environment about to go; their
	// failures are the engine's to report, never a reason to keep the environment.
	OnRemove(ctx context.Context, rec Record)
}

// Processes are the processes of the environments, as removing one sees them.
type Processes interface {
	// Release stops every process of an environment that goes, those of its dependencies with them,
	// and returns once they are stopped. None starts until end is called, once the environment is
	// removed or kept.
	Release(env string) (end func())
}

// Devices are the simulators and emulators the environments lease, as removing one sees them.
type Devices interface {
	// Release gives back every device an environment holds, those still booting for it included:
	// erased and shut down, back in their pools.
	Release(ctx context.Context, env string) error
}

// Services gives the environments their parts of the services of their workspace.
type Services interface {
	// Release gives back parts of the services of a workspace: those the record of an environment
	// says it was given (Record.Provisioned), never what a colony.yaml declares now, which a branch
	// changes. It is idempotent: a part released already, or never made, is no error, since a
	// removal cut short releases its parts again.
	Release(ctx context.Context, workspace string, parts []Provisioned) error
}

// Manager keeps the repositories of the root and makes and removes their environments.
type Manager struct {
	Paths       machine.Paths
	Registry    Registry
	Git         git.Git
	Cloner      cloner.Cloner
	Identity    git.Identity
	Credentials git.Credentials
	// Runs stops the runs of an environment before it goes; nil when no run engine works in this
	// process, which then runs none.
	Runs Runs
	// Processes stops the processes of an environment, those of its dependencies with them, once its
	// runs stopped and before its worktrees go; nil when no process runs in this process.
	Processes Processes
	// Services releases the parts of the services an environment was given; nil when none runs.
	Services Services
	// Devices gives back the devices of an environment removed, once its runs stopped; nil when
	// the Mac lends none.
	Devices Devices
	// Fetch fetches a bare clone with the credentials of the account whose request ctx is, on a
	// shared root, where nothing is fetched on its own: an environment starts from what its request
	// fetches. nil, Colony fetches itself, with Credentials.
	Fetch func(ctx context.Context, bare string) error
	// Room refuses a new environment when the volume of the root is too full; nil never refuses.
	Room func() error
	// Created is told each environment made, once it is ready; nil tells nothing.
	Created func(rec Record)
	// Removed is told each environment removed, once its record went; nil tells nothing.
	Removed func(rec Record)
	Now     func() time.Time
	Log     zerolog.Logger
}

// NewManager returns the manager of the repositories and environments under root.
func NewManager(root machine.Paths, registry Registry, g git.Git, c cloner.Cloner, identity git.Identity, credentials git.Credentials) *Manager {
	return &Manager{
		Paths: root, Registry: registry, Git: g, Cloner: c, Identity: identity, Credentials: credentials,
		Now: time.Now, Log: zerolog.Nop(),
	}
}

// branchName is a plain branch name: no option, no range, nothing git reads specially.
var branchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// validBranch says whether name may be given to git as a branch: never one git would read as a
// branch of origin or another ref.
func validBranch(name string) bool {
	return branchName.MatchString(name) && !strings.Contains(name, "..") && !strings.HasSuffix(name, "/") &&
		!strings.HasSuffix(name, ".lock") && !strings.Contains(name, "//") && !strings.Contains(name, "/.") &&
		!strings.HasPrefix(name, "origin/") && !strings.HasPrefix(name, "refs/") && name != "HEAD"
}

// Request is what makes an environment.
type Request struct {
	Name string
	Repo Repo
	// Branch is the branch of the environment; one of origin is taken up where it is.
	// colony/<name> from the default branch when empty.
	Branch string
	// Base is the ref of origin the work is checked against (origin/<feature> for a part of a
	// feature), which a new branch starts from; the default branch when empty.
	Base string
	// Data is the scenario of seed its database starts from; default when empty.
	Data string
	// From is an environment of the same repository whose last commit the new branch starts from,
	// its base the new one's: a session duplicated or forked from another. Its commits are in the
	// shared clone already: nothing is pushed. Its changes not committed are not taken.
	From string
	// Link is the absolute path of a link to the worktree of its repository, for a tool that looks
	// for the worktree at a path of its own; none when empty. It goes with the environment.
	Link string
}

// New makes an environment: its record first, creating, then the worktree of its repository on
// its branch, the folders of install cloned from base/ when its install files are the same, and
// its block of ports, then a worktree of each repository it depends on (depends). The registry is locked only to reserve the record and to mark it ready: the
// slow work holds no lock. A repository without a colony.yaml has no environment (NO_COLONY_FILE).
func (m *Manager) New(ctx context.Context, req Request) (rec Record, err error) {
	if err := m.check(req); err != nil {
		return Record{}, err
	}
	paths, err := PathsOf(m.Paths, req.Repo)
	if err != nil {
		return Record{}, err
	}
	if _, err := os.Stat(paths.Git()); err != nil {
		return Record{}, fmt.Errorf("%w: %s, colony repo add it first", ErrUnknownRepo, req.Repo)
	}
	if m.Room != nil {
		if err := m.Room(); err != nil {
			return Record{}, err
		}
	}
	config, err := m.Config(req.Repo)
	if err != nil {
		return Record{}, err
	}
	from := ""
	if req.From != "" {
		if from, req.Base, err = m.source(ctx, req); err != nil {
			return Record{}, err
		}
	}
	branch := req.Branch
	if branch == "" {
		branch = "colony/" + req.Name
	}
	dir, err := paths.Env(req.Name)
	if err != nil {
		return Record{}, err //nolint:wrapcheck // names what is invalid
	}
	if err := m.checkLink(req.Link, dir); err != nil {
		return Record{}, err
	}
	if from == "" {
		if err := m.fresh(ctx, req.Repo); err != nil {
			return Record{}, err
		}
	}
	reserved, err := m.reserve(req, config.Workspace, branch, dir)
	if err != nil {
		return Record{}, err
	}
	made := false
	defer func() {
		if err != nil {
			m.undo(context.WithoutCancel(ctx), req.Repo, reserved, made)
		}
	}()
	start, track := from, false
	if from == "" {
		if start, track, err = m.start(ctx, req.Repo, paths.Git(), branch, req.Base); err != nil {
			return Record{}, err
		}
	}
	file, err := m.fileAt(ctx, paths.Git(), start)
	if err != nil {
		return Record{}, err
	}
	if err := m.keepsWork(ctx, paths.Git(), branch); err != nil {
		return Record{}, err
	}
	// A worktree a removal cut short left unlocked, its folder gone, would hold its name and branch.
	if err := m.ForgetWorktrees(ctx, req.Repo, nil); err != nil {
		return Record{}, err
	}
	if err := m.free(ctx, paths.Git(), branch); err != nil {
		return Record{}, err
	}
	if err := m.addWorktree(ctx, req.Repo, git.Worktree{Dir: dir, Start: start, Branch: branch, Track: track, Lock: "colony env " + req.Name}); err != nil {
		return Record{}, err
	}
	made = true
	if err := m.configureWorktree(ctx, req.Name, dir, file); err != nil {
		return Record{}, err
	}
	head, err := m.Git.Resolve(ctx, dir, "HEAD")
	if err != nil {
		return Record{}, err
	}
	installed, err := m.Seed(ctx, file, paths.Base(), dir)
	if err != nil {
		return Record{}, err
	}
	named := ports(file, reserved.Block)
	deps, err := m.dependencies(ctx, req, config.Workspace, file, reserved.Block, named)
	if err != nil {
		return Record{}, err
	}
	var madeDeps []dependency
	defer func() {
		if err != nil {
			m.undoDependencies(context.WithoutCancel(ctx), req.Name, madeDeps)
		}
	}()
	if madeDeps, err = m.makeDependencies(ctx, req.Name, deps); err != nil {
		return Record{}, err
	}
	if err := link(req.Link, dir); err != nil {
		return Record{}, err
	}
	rec, err = m.ready(req.Name, func(r *Record) {
		r.Checkouts[0].Start = head
		r.Ports = named
		r.Installed = installed
	})
	if err == nil && m.Created != nil {
		m.Created(rec)
	}
	return rec, err
}

// check refuses a request no environment can be made for.
func (m *Manager) check(req Request) error {
	if err := ValidName(req.Name); err != nil {
		return err
	}
	if req.Name == "base" || strings.HasPrefix(req.Name, "base-") {
		// The names of base/, whose home the environments read (GRADLE_RO_DEP_CACHE): never one of
		// an environment, which would write there.
		return fmt.Errorf("%w: %q is kept for base/", ErrInvalidName, req.Name)
	}
	if req.Branch != "" && !validBranch(req.Branch) {
		return fmt.Errorf("%w: %q", ErrInvalidBranch, req.Branch)
	}
	if feature, ok := strings.CutPrefix(req.Base, "origin/"); req.Base != "" && (!ok || !validBranch(feature)) {
		return fmt.Errorf("%w: %q, write origin/<branch>", ErrInvalidBase, req.Base)
	}
	if req.From != "" {
		if err := ValidName(req.From); err != nil {
			return err
		}
		if req.From == req.Name || req.Base != "" {
			return fmt.Errorf("%w: %s starts from %s, whose base it takes: neither itself nor a base of its own", ErrInvalidSource, req.Name, req.From)
		}
	}
	return nil
}

// source is the last commit of the environment a new one starts from (Request.From), and its
// base, which the new one takes.
func (m *Manager) source(ctx context.Context, req Request) (commit, base string, err error) {
	rec, err := m.Registry.Load(req.From)
	if err != nil {
		return "", "", err
	}
	i := slices.IndexFunc(rec.Checkouts, func(c Checkout) bool { return !c.ReadOnly })
	if i < 0 || rec.Checkouts[i].Repo != req.Repo.String() {
		return "", "", fmt.Errorf("%w: %s works in no worktree of %s", ErrInvalidSource, req.From, req.Repo)
	}
	if rec.State != StateReady {
		return "", "", fmt.Errorf("%w: %s is %s", ErrInvalidSource, req.From, rec.State)
	}
	commit, err = m.Git.Resolve(ctx, rec.Checkouts[i].Path, "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("the last commit of %s: %w", req.From, err)
	}
	return commit, rec.Checkouts[i].Base, nil
}

// reserve writes the record of a new environment, creating, under the lock of the registry: its
// name, its block of ports and its Redis database are taken before the slow work starts, and the
// cleanup knows its folder from the start.
func (m *Manager) reserve(req Request, workspace, branch, dir string) (Record, error) {
	unlock, err := m.Registry.Lock()
	if err != nil {
		return Record{}, err
	}
	defer unlock()
	if _, err := m.Registry.Load(req.Name); err == nil {
		return Record{}, fmt.Errorf("%w: %s", ErrEnvExists, req.Name)
	} else if !errors.Is(err, ErrEnvNotFound) {
		return Record{}, err
	}
	if _, err := os.Lstat(dir); err == nil {
		return Record{}, fmt.Errorf("%w: a folder no environment records is left at %s, which colony gc removes", ErrEnvExists, dir)
	}
	records, err := m.Registry.List()
	if err != nil {
		return Record{}, err
	}
	block, err := FreeBlock(records)
	if err != nil {
		return Record{}, err
	}
	redis, err := FreeRedis(records)
	if err != nil {
		return Record{}, err
	}
	now := m.Now().UTC()
	rec := Record{
		Name:      req.Name,
		Created:   now,
		Workspace: workspace,
		Checkouts: []Checkout{{Repo: req.Repo.String(), Path: dir, Branch: branch, Base: req.Base}},
		Block:     block,
		Ports:     map[string]int{},
		Redis:     redis,
		Data:      req.Data,
		Link:      req.Link,
		State:     StateCreating,
		Since:     now,
	}
	if err := m.Registry.Save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// ready marks an environment being made ready, with what its making found.
func (m *Manager) ready(name string, change func(rec *Record)) (Record, error) {
	unlock, err := m.Registry.Lock()
	if err != nil {
		return Record{}, err
	}
	defer unlock()
	rec, err := m.Registry.Load(name)
	if err != nil {
		return Record{}, err
	}
	change(&rec)
	rec.State, rec.Since = StateReady, m.Now().UTC()
	if err := m.Registry.Save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// undo takes back what a New that failed made: its worktree and its branch, then its record.
func (m *Manager) undo(ctx context.Context, repo Repo, rec Record, made bool) {
	if made {
		c := rec.Checkouts[0]
		if err := unlink(rec.Link, c.Path); err != nil {
			m.Log.Warn().Err(err).Str("env", rec.Name).Msg("the link of an environment that failed to be made is left")
		}
		if err := m.discardWorktree(ctx, repo, c.Path); err != nil {
			m.Log.Warn().Err(err).Str("env", rec.Name).Msg("the worktree of an environment that failed to be made is left")
		}
		// Its branch holds nothing of its own yet: keepsWork made sure, before it was reset.
		if err := m.deleteBranch(ctx, repo, c.Branch); err != nil {
			m.Log.Warn().Err(err).Str("env", rec.Name).Msg("the branch of an environment that failed to be made is left")
		}
		m.emptyTrash()
	}
	unlock, err := m.Registry.Lock()
	if err != nil {
		m.Log.Warn().Err(err).Str("env", rec.Name).Msg("the record of an environment that failed to be made is left")
		return
	}
	defer unlock()
	if err := m.Registry.Delete(rec.Name); err != nil {
		m.Log.Warn().Err(err).Str("env", rec.Name).Msg("the record of an environment that failed to be made is left")
	}
}

// start is where the worktree of an environment starts, as the full name of a ref of origin,
// which no local branch can be taken for: a branch of origin, taken up where it is (tracking it);
// a new branch from its base (origin/<feature>), fetched once when the clone does not have it yet;
// else from the default branch.
func (m *Manager) start(ctx context.Context, repo Repo, bare, branch, base string) (start string, track bool, err error) {
	if _, err := m.Git.Resolve(ctx, bare, "refs/remotes/origin/"+branch); err == nil {
		return "refs/remotes/origin/" + branch, true, nil
	} else if !errors.Is(err, git.ErrNoRef) {
		return "", false, err
	}
	if base == "" {
		head, err := m.Git.DefaultBranch(ctx, bare)
		if err != nil {
			return "", false, fmt.Errorf("default branch of %s: %w", repo, err)
		}
		return head, false, nil
	}
	_, err = m.Git.Resolve(ctx, bare, "refs/remotes/"+base)
	if errors.Is(err, git.ErrNoRef) {
		// A shared branch pushed since the last fetch (a feature just started): fetched once.
		if err := m.Sync(ctx, repo); err != nil {
			return "", false, err
		}
		_, err = m.Git.Resolve(ctx, bare, "refs/remotes/"+base)
		if errors.Is(err, git.ErrNoRef) {
			return "", false, fmt.Errorf("%w: %s is not a branch of origin", ErrInvalidBase, base)
		}
	}
	if err != nil {
		return "", false, err
	}
	return "refs/remotes/" + base, false, nil
}

// fileAt reads the colony.yaml of a revision of a repository. One the revision does not have is
// NO_COLONY_FILE; any other failure of git is an error of its own, never taken for no file. A file
// that does not read is refused, and so is one with problems: what colony validate lists, what a
// later version of Colony brings (NOT_YET_SUPPORTED) first.
func (m *Manager) fileAt(ctx context.Context, dir, rev string) (*colonyfile.File, error) {
	data, err := m.Git.ReadFile(ctx, dir, rev, colonyfile.FileName)
	if errors.Is(err, git.ErrNoPath) {
		return nil, fmt.Errorf("%w: %s has no %s: an environment of Colony needs one, pushed", colonyfile.ErrNoFile, rev, colonyfile.FileName)
	}
	if err != nil {
		return nil, fmt.Errorf("read the %s of %s: %w", colonyfile.FileName, rev, err)
	}
	f, problems, err := colonyfile.Check(data)
	if err != nil {
		return nil, err //nolint:wrapcheck // ErrInvalidFile, naming the line
	}
	if len(problems) == 0 {
		return f, nil
	}
	refusal := colonyfile.ErrProblems
	texts := make([]string, 0, len(problems))
	for _, p := range problems {
		if strings.HasPrefix(p.Message, colonyfile.NotYetSupported) {
			refusal = ErrNotYetSupported
		}
		texts = append(texts, p.String())
	}
	return nil, fmt.Errorf("%w: the %s of %s: %s (colony validate lists them)", refusal, colonyfile.FileName, rev, strings.Join(texts, "; "))
}

// keepsWork refuses to make an environment on a local branch that holds commits origin lacks: git
// would reset it to its start, and they would be lost. Such a branch is left by an environment the
// cleanup removed with its worktree gone.
func (m *Manager) keepsWork(ctx context.Context, bare, branch string) error {
	commit, err := m.Git.Resolve(ctx, bare, "refs/heads/"+branch)
	if errors.Is(err, git.ErrNoRef) {
		return nil
	}
	if err != nil {
		return err
	}
	unsaved, err := m.unsaved(ctx, bare, commit)
	if err != nil {
		return err
	}
	if len(unsaved) > 0 {
		return fmt.Errorf("%w: the branch %s holds %d commits origin lacks (%s): push it, delete it, or name another branch",
			ErrUnpushed, branch, len(unsaved), short(unsaved[0]))
	}
	return nil
}

// free refuses a branch another worktree of the clone has checked out (an environment, base/):
// git would refuse it too, saying less.
func (m *Manager) free(ctx context.Context, bare, branch string) error {
	listed, err := m.Git.ListWorktrees(ctx, bare)
	if err != nil {
		return err //nolint:wrapcheck // the error of git names what failed
	}
	for _, w := range listed {
		if w.Branch == "refs/heads/"+branch {
			return fmt.Errorf("%w: %s is checked out in %s: name another branch", ErrBranchCheckedOut, branch, w.Dir)
		}
	}
	return nil
}

// addWorktree adds a worktree to the clone of a repository, under the lock of the repository: it
// writes a branch and the records of the worktrees of the clone.
func (m *Manager) addWorktree(ctx context.Context, repo Repo, w git.Worktree) error {
	unlock, err := m.lockRepo(repo)
	if err != nil {
		return err
	}
	defer unlock()
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	if err := m.configure(ctx, paths.Git()); err != nil {
		return err
	}
	return m.Git.AddWorktree(ctx, paths.Git(), w) //nolint:wrapcheck // the error of git names what failed
}

// configureWorktree sets, in the configuration of the worktree alone, who commits in it and how
// (Identity), and the hooks its repository declares, which run in it.
func (m *Manager) configureWorktree(ctx context.Context, name, dir string, f *colonyfile.File) error {
	settings, err := m.Identity.Settings(ctx, name)
	if err != nil {
		return fmt.Errorf("the identity of %s: %w", name, err)
	}
	if f.Git != nil && f.Git.Hooks != "" {
		if settings == nil {
			settings = map[string]string{}
		}
		settings["core.hooksPath"] = filepath.Join(dir, f.Git.Hooks)
	}
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		if err := m.Git.SetWorktreeConfig(ctx, dir, key, settings[key]); err != nil {
			return err //nolint:wrapcheck // the error of git names what failed
		}
	}
	return nil
}

// Seed clones the install folders of from (base/) into the worktree dir when their install files
// are the same, and returns the key it installed; "" when it could not (no base/, other files), the
// worktree installing itself then. base/ is resolved to its buffer once, and held: the key and
// every folder come from the same buffer, which no pass of base/ prepares meanwhile.
func (m *Manager) Seed(ctx context.Context, f *colonyfile.File, from, dir string) (string, error) {
	if f.Install == nil || len(f.Install.Clone) == 0 {
		return "", nil
	}
	buffer, release, err := holdBase(from)
	if err != nil || buffer == "" {
		return "", err
	}
	defer release()
	key, err := Key(dir, f.Install.When)
	if err != nil {
		return "", err
	}
	fromKey, err := Key(buffer, f.Install.When)
	if err != nil || fromKey != key {
		return "", err
	}
	for _, folder := range f.Install.Clone {
		src, err := inside(buffer, folder)
		if err != nil {
			return "", err
		}
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		dst, err := inside(dir, folder)
		if err != nil {
			return "", err
		}
		if err := os.RemoveAll(dst); err != nil {
			return "", fmt.Errorf("clear %s: %w", folder, err)
		}
		if err := m.Cloner.Clone(ctx, src, dst); err != nil {
			return "", err //nolint:wrapcheck // the cloner names what it cloned
		}
	}
	return key, nil
}

// inside is the folder rel of the folder root, refused (ErrUnsafePath) when it would be elsewhere:
// rel absolute, root itself or leaving it, or a link on its way, a link of the repository or of an
// agent that would have Colony remove and write outside the worktree.
func inside(root, rel string) (string, error) {
	if !filepath.IsLocal(rel) || filepath.Clean(rel) == "." {
		return "", fmt.Errorf("%w: %q is not a folder inside the worktree", ErrUnsafePath, rel)
	}
	path := root
	for part := range strings.SplitSeq(filepath.Clean(rel), string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: %s: %w", ErrUnsafePath, path, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s is a link: Colony would remove and write where it leads", ErrUnsafePath, path)
		}
	}
	// A second guard: the folders that exist on its way are within root, as their real paths say.
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrUnsafePath, root, err)
	}
	near := filepath.Join(root, rel)
	for {
		if resolved, err := filepath.EvalSymlinks(near); err == nil {
			if within, err := filepath.Rel(real, resolved); err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("%w: %s leads out of %s", ErrUnsafePath, rel, root)
			}
			break
		}
		near = filepath.Dir(near)
	}
	return filepath.Join(root, rel), nil
}

// MarkInstalled records the key an environment was installed for.
func (m *Manager) MarkInstalled(name, key string) error {
	return m.update(name, func(rec *Record) { rec.Installed = key })
}

// MarkMigrated records the key of the migrations the database of an environment was migrated for.
func (m *Manager) MarkMigrated(name, key string) error {
	return m.update(name, func(rec *Record) { rec.Migrated = key })
}

// SetData records the scenario the database of an environment starts from, its migrations to
// be applied again.
func (m *Manager) SetData(name, scenario string) error {
	return m.update(name, func(rec *Record) { rec.Data, rec.Migrated = scenario, "" })
}

// Held lists the parts of the services the record of an environment holds. It reads the record
// without the lock of the registry: a record is always replaced whole, never seen half written.
func (m *Manager) Held(_ context.Context, name string) ([]Provisioned, error) {
	rec, err := m.Registry.Load(name)
	if err != nil {
		return nil, err
	}
	return rec.Provisioned, nil
}

// Provisioned keeps parts of the services on the record of an environment, before they are made:
// removing it gives back what was made for it, the record and never colony.yaml saying what. A
// part kept twice is kept once.
func (m *Manager) Provisioned(_ context.Context, name string, parts []Provisioned) error {
	return m.update(name, func(rec *Record) {
		for _, p := range parts {
			if !slices.Contains(rec.Provisioned, p) {
				rec.Provisioned = append(rec.Provisioned, p)
			}
		}
	})
}

func (m *Manager) update(name string, change func(rec *Record)) error {
	unlock, err := m.Registry.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := m.Registry.Load(name)
	if err != nil {
		return err
	}
	change(&rec)
	return m.Registry.Save(rec)
}

// Key hashes the files of a worktree the patterns name (path/** for a whole folder), in order.
func Key(dir string, patterns []string) (string, error) {
	var files []string
	for _, p := range patterns {
		if folder, ok := strings.CutSuffix(p, "/**"); ok {
			err := filepath.WalkDir(filepath.Join(dir, folder), func(path string, d fs.DirEntry, err error) error {
				if errors.Is(err, fs.ErrNotExist) {
					return filepath.SkipDir
				}
				if err != nil {
					return err
				}
				if !d.IsDir() {
					files = append(files, path)
				}
				return nil
			})
			if err != nil {
				return "", fmt.Errorf("key %s: %w", p, err)
			}
			continue
		}
		matches, err := filepath.Glob(filepath.Join(dir, p))
		if err != nil {
			return "", fmt.Errorf("key %s: %w", p, err)
		}
		files = append(files, matches...)
	}
	slices.Sort(files)
	h := sha256.New()
	for _, path := range slices.Compact(files) {
		rel, _ := filepath.Rel(dir, path)
		_, _ = io.WriteString(h, rel+"\x00")
		data, err := os.ReadFile(path) //nolint:gosec // a file of the worktree the file declares
		if err != nil {
			return "", fmt.Errorf("key %s: %w", rel, err)
		}
		_, _ = h.Write(data)
		_, _ = io.WriteString(h, "\x00")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ports names the ports of the block after the file, in order.
func ports(f *colonyfile.File, block int) map[string]int {
	named := map[string]int{}
	for i, name := range f.Ports {
		named[name] = block + i
	}
	return named
}

// Find returns the environment whose worktree holds dir, by the path it was recorded under or by
// any other path to the same folder: the folder of a caller is its real path, without the links on
// the way to it (/tmp is /private/tmp on macOS).
func (m *Manager) Find(dir string) (Record, error) {
	records, err := m.Registry.List()
	if err != nil {
		return Record{}, err
	}
	if rec, ok := holding(records, filepath.Clean(dir), filepath.Clean); ok {
		return rec, nil
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		if rec, ok := holding(records, resolved, realPath); ok {
			return rec, nil
		}
	}
	return Record{}, fmt.Errorf("%w: %s is in no environment", ErrEnvNotFound, dir)
}

// holding returns the record a checkout of which holds dir, the path of each as path gives it.
func holding(records []Record, dir string, path func(string) string) (Record, bool) {
	for _, rec := range records {
		for _, c := range rec.Checkouts {
			p := path(c.Path)
			if dir == p || strings.HasPrefix(dir, p+string(filepath.Separator)) {
				return rec, true
			}
		}
	}
	return Record{}, false
}

// realPath is path without the links on the way to it: those of the part of it that exists, when
// the rest is gone (the folder of a worktree removed).
func realPath(path string) string {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(realPath(parent), filepath.Base(path))
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}
