package env

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/machine"
)

// Errors of the removal of an environment that would lose work.
var (
	// ErrUncommitted keeps an environment whose worktree holds changes not committed, or whose
	// state cannot be read.
	ErrUncommitted = errors.New("UNCOMMITTED_WORK")
	// ErrUnpushed keeps an environment whose branch holds commits origin lacks.
	ErrUnpushed = errors.New("UNPUSHED_WORK")
)

// Remove removes an environment: its runs and its processes stopped, its devices given back, the
// parts of the services it was given released, its worktrees and their local branches, its record,
// its home and its shims; its logs stay. Its runs, its devices and its processes stop and it is
// marked removing before its work is looked at, so that nothing changes its worktree meanwhile;
// none of its processes starts again until the removal ends. Unless discard, it removes no work: an environment whose worktree holds
// changes not committed, or whose state cannot be read, is kept (UNCOMMITTED_WORK), and so is one
// whose branch, or the worktree of a dependency, holds commits origin lacks (UNPUSHED_WORK); it is
// ready again then. A part of a service that cannot be released keeps it too, to try again.
func (m *Manager) Remove(ctx context.Context, name string, discard bool) error {
	rec, err := m.Registry.Load(name)
	if err != nil {
		return err
	}
	if rec.State == StateCreating && !rec.Unfinished(m.Now()) {
		return fmt.Errorf("%w: %s is being made", ErrEnvBusy, name)
	}
	rec, back, lift, err := m.removing(ctx, rec)
	defer lift()
	if err != nil {
		return err
	}
	if !discard {
		if err := m.saved(ctx, rec); err != nil {
			return m.keep(rec.Name, back, err)
		}
	}
	return m.remove(ctx, rec, back, false)
}

// Drop removes an environment whose worktree is gone, or that a stopped Colony left being made or
// removed, as Remove does, a branch holding commits origin lacks kept and logged. One left
// removing whose worktree is still there is looked at again, never removed blind: what holds work
// is kept, ready again. One left being made is Colony's own work, which no agent was given.
func (m *Manager) Drop(ctx context.Context, name string) error {
	rec, err := m.Registry.Load(name)
	if err != nil {
		return err
	}
	check := false
	if rec.State == StateRemoving {
		if own := ownPath(rec); own != "" {
			_, statErr := os.Lstat(own)
			check = !errors.Is(statErr, fs.ErrNotExist)
		}
	}
	rec, back, lift, err := m.removing(ctx, rec)
	defer lift()
	if err != nil {
		return err
	}
	if check {
		if err := m.saved(ctx, rec); err != nil {
			return m.keep(rec.Name, StateReady, err)
		}
	}
	return m.remove(ctx, rec, back, true)
}

// ownPath is the worktree of the repository of an environment, its first one not read only.
func ownPath(rec Record) string {
	for _, c := range rec.Checkouts {
		if !c.ReadOnly {
			return c.Path
		}
	}
	return ""
}

// removing stops the runs and the processes of an environment and marks it removing; it returns the
// record, the state it goes back to when it is kept, and lift, which lets its processes start again
// once the removal ended, the environment removed or kept.
func (m *Manager) removing(ctx context.Context, rec Record) (_ Record, back string, lift func(), err error) {
	lift = func() {}
	back = rec.State
	if back == StateRemoving {
		back = StateReady
	}
	if m.Runs != nil {
		if err := m.Runs.Stop(ctx, rec.Name); err != nil {
			return Record{}, "", lift, fmt.Errorf("stop the runs of %s: %w", rec.Name, err)
		}
	}
	// After its runs, none of which leases a device of it once they are given back: the build of
	// the app of a device in progress stops with them, never changing the worktree while its work
	// is looked at. A device that cannot rest is removed from its pool: it keeps nothing of the
	// environment.
	if m.Devices != nil {
		if err := m.Devices.Release(ctx, rec.Name); err != nil {
			m.Log.Warn().Err(err).Str("env", rec.Name).Msg("a device of an environment removed did not go back to rest")
		}
	}
	// After its runs: none of them starts a process of it once its processes are stopped.
	if m.Processes != nil {
		lift = m.Processes.Release(rec.Name)
	}
	rec, err = m.mark(rec.Name, StateRemoving)
	return rec, back, lift, err
}

// keep puts an environment kept back in its state, and returns why it was kept.
func (m *Manager) keep(name, state string, why error) error {
	if _, err := m.mark(name, state); err != nil {
		return errors.Join(why, err)
	}
	return why
}

func (m *Manager) remove(ctx context.Context, rec Record, back string, keepUnsaved bool) error {
	if m.Runs != nil {
		m.Runs.OnRemove(ctx, rec)
	}
	if m.Services != nil && len(rec.Provisioned) > 0 {
		if err := m.Services.Release(ctx, rec.Workspace, rec.Provisioned); err != nil {
			return m.keep(rec.Name, back, fmt.Errorf("release the services of %s: %w", rec.Name, err))
		}
	}
	for _, c := range rec.Checkouts {
		repo, err := ParseRepo(c.Repo)
		if err != nil {
			return err
		}
		paths, err := PathsOf(m.Paths, repo)
		if err != nil {
			return err
		}
		on, err := m.branchOf(ctx, paths.Git(), c.Path)
		if err != nil {
			return err
		}
		if err := m.discardWorktree(ctx, repo, c.Path); err != nil {
			return err
		}
		if c.ReadOnly || c.Branch == "" {
			continue
		}
		if err := m.dropBranches(ctx, repo, rec.Name, c.Branch, on, keepUnsaved); err != nil {
			return err
		}
	}
	if err := unlink(rec.Link, ownPath(rec)); err != nil {
		m.Log.Warn().Err(err).Str("env", rec.Name).Msg("the link of an environment removed is left")
	}
	if err := m.forget(rec.Name); err != nil {
		return err
	}
	if m.Removed != nil {
		m.Removed(rec)
	}
	// What only the environment used goes with it: its home may hold the token of an account, and
	// an environment made again under its name starts afresh. Its logs stay (Cleanup).
	for _, c := range rec.Checkouts {
		for _, path := range m.ownFolders(c.Repo, rec.Name) {
			if err := m.toTrash(path); err != nil {
				m.Log.Warn().Err(err).Str("path", path).Msg("left for colony gc")
			}
		}
	}
	m.emptyTrash()
	return nil
}

// branchOf is the branch a worktree is on, which an agent may have renamed or left for another
// since its environment was made; "" when it is detached, or no longer a worktree of the clone.
func (m *Manager) branchOf(ctx context.Context, bare, dir string) (string, error) {
	listed, err := m.Git.ListWorktrees(ctx, bare)
	if err != nil {
		return "", err //nolint:wrapcheck // the error of git names what failed
	}
	for _, w := range listed {
		if SamePath(w.Dir, dir) {
			return strings.TrimPrefix(w.Branch, "refs/heads/"), nil
		}
	}
	return "", nil
}

// dropBranches deletes the local branches an environment removed leaves: own, the one it was made
// on, and on, the one its worktree was on. An own branch gone while the worktree is on another was
// renamed: the new name is its own. Any other branch the worktree was on is kept when it holds
// commits origin lacks, even when the work of the environment is discarded: it may be the one of
// other work.
func (m *Manager) dropBranches(ctx context.Context, repo Repo, name, own, on string, keepUnsaved bool) error {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	if on != "" && on != own {
		_, err := m.Git.Resolve(ctx, paths.Git(), "refs/heads/"+own)
		switch {
		case errors.Is(err, git.ErrNoRef):
			own = on
		case err != nil:
			return err //nolint:wrapcheck // the error of git names what failed
		}
	}
	if err := m.dropBranch(ctx, repo, name, own, keepUnsaved); err != nil {
		return err
	}
	if on == "" || on == own {
		return nil
	}
	return m.dropBranch(ctx, repo, name, on, true)
}

// dropBranch deletes a local branch of an environment removed; keepUnsaved keeps one holding
// commits origin lacks, and logs it.
func (m *Manager) dropBranch(ctx context.Context, repo Repo, name, branch string, keepUnsaved bool) error {
	if keepUnsaved {
		paths, err := PathsOf(m.Paths, repo)
		if err != nil {
			return err
		}
		if err := m.keepsWork(ctx, paths.Git(), branch); err != nil {
			m.Log.Warn().Err(err).Str("env", name).Str("branch", branch).Msg("the branch of an environment removed is kept")
			return nil
		}
	}
	return m.deleteBranch(ctx, repo, branch)
}

// ownFolders are the folders only the environment name uses in the repository repo: its home and
// its shims.
func (m *Manager) ownFolders(repo, name string) []string {
	r, err := ParseRepo(repo)
	if err != nil {
		return nil
	}
	paths, err := PathsOf(m.Paths, r)
	if err != nil {
		return nil
	}
	var folders []string
	if home, err := paths.Home(name); err == nil {
		folders = append(folders, home)
	}
	if shims, err := ShimsOf(m.Paths, r, name); err == nil {
		folders = append(folders, shims)
	}
	return folders
}

// mark sets the state of an environment under the lock of the registry, its record read again.
func (m *Manager) mark(name, state string) (Record, error) {
	unlock, err := m.Registry.Lock()
	if err != nil {
		return Record{}, err
	}
	defer unlock()
	rec, err := m.Registry.Load(name)
	if err != nil {
		return Record{}, err
	}
	rec.State, rec.Since = state, m.Now().UTC()
	if err := m.Registry.Save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// forget deletes the record of an environment under the lock of the registry.
func (m *Manager) forget(name string) error {
	unlock, err := m.Registry.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	return m.Registry.Delete(name)
}

// saved returns nil when removing an environment loses no work: no change its worktrees have not
// committed, no commit origin lacks on their branch or where they are. A state it cannot read
// keeps the environment. Origin is fetched once when commits seem to be missing from it: a pull
// request merged by rebase holds them under other commits, which only a fetch brings.
func (m *Manager) saved(ctx context.Context, rec Record) error {
	for _, c := range rec.Checkouts {
		repo, err := ParseRepo(c.Repo)
		if err != nil {
			return err
		}
		paths, err := PathsOf(m.Paths, repo)
		if err != nil {
			return err
		}
		var commits []string
		if c.ReadOnly {
			commits, err = m.committed(ctx, c)
		} else {
			commits, err = m.held(ctx, paths.Git(), c)
		}
		if err != nil {
			return err
		}
		unsaved, err := m.unsavedOf(ctx, paths.Git(), commits)
		if err != nil {
			return fmt.Errorf("%w: %s, kept: %w", ErrUnpushed, c.Path, err)
		}
		if len(unsaved) == 0 {
			continue
		}
		if err := m.Sync(ctx, repo); err != nil {
			return fmt.Errorf("%w: %s holds %d commits origin lacks as last fetched, and origin cannot be fetched again: %w",
				ErrUnpushed, c.Path, len(unsaved), err)
		}
		if unsaved, err = m.unsavedOf(ctx, paths.Git(), commits); err != nil {
			return fmt.Errorf("%w: %s, kept: %w", ErrUnpushed, c.Path, err)
		}
		if len(unsaved) > 0 {
			return fmt.Errorf("%w: %s holds %d commits origin lacks (%s), kept: push them, or colony env rm --discard",
				ErrUnpushed, c.Path, len(unsaved), short(unsaved[0]))
		}
	}
	return nil
}

// held lists the commits a checkout holds: where its worktree is, and its branch. A worktree that
// holds changes not committed, or whose state cannot be read, fails with ErrUncommitted.
// committed is where the worktree of a dependency is, what an agent committed there included: the
// changes it holds are those of the processes of the dependency, which go with the environment.
func (m *Manager) committed(ctx context.Context, c Checkout) ([]string, error) {
	if _, err := os.Stat(c.Path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("%w: the state of %s cannot be read, kept: %w", ErrUncommitted, c.Path, err)
	}
	head, err := m.Git.Resolve(ctx, c.Path, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("%w: the state of %s cannot be read, kept: %w", ErrUncommitted, c.Path, err)
	}
	return []string{head}, nil
}

func (m *Manager) held(ctx context.Context, bare string, c Checkout) ([]string, error) {
	var commits []string
	if _, err := os.Stat(c.Path); err == nil {
		status, err := m.Git.Status(ctx, c.Path)
		if err != nil {
			return nil, fmt.Errorf("%w: the state of %s cannot be read, kept: %w", ErrUncommitted, c.Path, err)
		}
		if len(status) > 0 {
			return nil, fmt.Errorf("%w: %s holds %d changes not committed (%s), kept: commit and push them, or colony env rm --discard",
				ErrUncommitted, c.Path, len(status), strings.TrimSpace(status[0]))
		}
		head, err := m.Git.Resolve(ctx, c.Path, "HEAD")
		if err != nil {
			return nil, fmt.Errorf("%w: the state of %s cannot be read, kept: %w", ErrUncommitted, c.Path, err)
		}
		commits = append(commits, head)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: the state of %s cannot be read, kept: %w", ErrUncommitted, c.Path, err)
	}
	if c.Branch != "" {
		branch, err := m.Git.Resolve(ctx, bare, "refs/heads/"+c.Branch)
		switch {
		case err == nil && !slices.Contains(commits, branch):
			commits = append(commits, branch)
		case err != nil && !errors.Is(err, git.ErrNoRef):
			return nil, fmt.Errorf("%w: the branch %s cannot be read, kept: %w", ErrUncommitted, c.Branch, err)
		}
	}
	return commits, nil
}

// unsavedOf lists the commits reachable from any of commits that origin lacks.
func (m *Manager) unsavedOf(ctx context.Context, bare string, commits []string) ([]string, error) {
	var all []string
	for _, commit := range commits {
		unsaved, err := m.unsaved(ctx, bare, commit)
		if err != nil {
			return nil, err
		}
		for _, u := range unsaved {
			if !slices.Contains(all, u) {
				all = append(all, u)
			}
		}
	}
	return all, nil
}

// unsaved lists the commits reachable from rev that origin lacks: reachable from no ref of origin,
// but those whose change the default branch of origin holds under another commit (git cherry), so
// that a pull request merged by rebase does not keep its environment. A merge commit, which git
// cherry never names, is never saved that way: its resolution of a conflict is work of its own.
func (m *Manager) unsaved(ctx context.Context, bare, rev string) ([]string, error) {
	unpushed, err := m.Git.Unpushed(ctx, bare, rev)
	if err != nil || len(unpushed) == 0 {
		return nil, err //nolint:wrapcheck // the error of git names what failed
	}
	applied, err := m.Git.Applied(ctx, bare, "refs/remotes/origin/HEAD", rev)
	if err != nil {
		return nil, err //nolint:wrapcheck // the error of git names what failed
	}
	return slices.DeleteFunc(unpushed, func(c string) bool { return slices.Contains(applied, c) }), nil
}

// CheckWork returns nil when removing dir, a worktree of a repository no environment records,
// loses no work: no change it has not committed and, detached, no commit origin lacks where it is
// (on a branch, the branch keeps its commits). A state it cannot read is work.
func (m *Manager) CheckWork(ctx context.Context, repo Repo, dir string) error {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	status, err := m.Git.Status(ctx, dir)
	if err != nil {
		return fmt.Errorf("%w: the state of %s cannot be read: %w", ErrUncommitted, dir, err)
	}
	if len(status) > 0 {
		return fmt.Errorf("%w: %s holds %d changes not committed", ErrUncommitted, dir, len(status))
	}
	listed, err := m.Git.ListWorktrees(ctx, paths.Git())
	if err != nil {
		return fmt.Errorf("%w: the worktrees of %s cannot be read: %w", ErrUncommitted, repo, err)
	}
	for _, w := range listed {
		if !SamePath(w.Dir, dir) {
			continue
		}
		if w.Branch != "" {
			return nil
		}
		unsaved, err := m.unsaved(ctx, paths.Git(), w.Head)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrUnpushed, dir, err)
		}
		if len(unsaved) > 0 {
			return fmt.Errorf("%w: %s, detached, holds %d commits origin lacks (%s)", ErrUnpushed, dir, len(unsaved), short(unsaved[0]))
		}
		return nil
	}
	return fmt.Errorf("%w: %s is no worktree of %s", ErrUncommitted, dir, repo)
}

// Missing lists the worktrees under envs/ of a repository its clone keeps locked while their
// folder is gone and no environment records them: left by a removal cut short between moving a
// folder and having the clone forget it. A later environment of that name could not be made.
func (m *Manager) Missing(ctx context.Context, repo Repo) ([]string, error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return nil, err
	}
	listed, err := m.Git.ListWorktrees(ctx, paths.Git())
	if err != nil {
		return nil, err //nolint:wrapcheck // the error of git names what failed
	}
	records, err := m.Registry.List()
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, w := range listed {
		if !w.Locked || !within(paths.Envs(), w.Dir) {
			continue
		}
		if _, err := os.Lstat(w.Dir); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if !slices.ContainsFunc(records, func(rec Record) bool {
			return slices.ContainsFunc(rec.Checkouts, func(c Checkout) bool { return SamePath(c.Path, w.Dir) })
		}) {
			missing = append(missing, w.Dir)
		}
	}
	return missing, nil
}

// SamePath says whether two paths name the same place, the links on their way resolved, a folder
// gone too: the root may be named through a link (/tmp is /private/tmp on macOS), and a record
// holds the path it was made under.
func SamePath(a, b string) bool {
	return realPath(a) == realPath(b)
}

// within says whether path is under root, the links on the way to root resolved.
func within(root, path string) bool {
	rel, err := filepath.Rel(realPath(root), realPath(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// discardWorktree removes a worktree: unlocked first, so that a removal cut short never leaves the
// clone keeping locked a worktree whose folder is gone, then moved into the trash in one rename,
// then forgotten by its clone under the lock of the repository. Its files are deleted with the
// trash, holding no lock. A worktree already gone is forgotten all the same.
func (m *Manager) discardWorktree(ctx context.Context, repo Repo, dir string) error {
	if err := m.UnlockWorktree(ctx, repo, dir); err != nil {
		return err
	}
	if err := m.toTrash(dir); err != nil {
		return err
	}
	return m.ForgetWorktrees(ctx, repo, []string{dir})
}

// UnlockWorktree unlocks a worktree of the clone of a repository, under its lock: a prune forgets
// it once its folder is gone.
func (m *Manager) UnlockWorktree(ctx context.Context, repo Repo, dir string) error {
	unlock, err := m.lockRepo(repo)
	if err != nil {
		return err
	}
	defer unlock()
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	return m.Git.UnlockWorktree(ctx, paths.Git(), dir) //nolint:wrapcheck // the error of git names what failed
}

// ForgetWorktrees has the clone of a repository forget worktrees whose folders went, locked ones
// too, under the lock of the repository.
func (m *Manager) ForgetWorktrees(ctx context.Context, repo Repo, dirs []string) error {
	unlock, err := m.lockRepo(repo)
	if err != nil {
		return err
	}
	defer unlock()
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	bare := paths.Git()
	for _, dir := range dirs {
		if err := m.Git.UnlockWorktree(ctx, bare, dir); err != nil {
			return err //nolint:wrapcheck // the error of git names what failed
		}
	}
	return m.Git.PruneWorktrees(ctx, bare) //nolint:wrapcheck // the error of git names what failed
}

// deleteBranch deletes a local branch of a repository, under its lock.
func (m *Manager) deleteBranch(ctx context.Context, repo Repo, branch string) error {
	unlock, err := m.lockRepo(repo)
	if err != nil {
		return err
	}
	defer unlock()
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	return m.Git.DeleteBranch(ctx, paths.Git(), branch) //nolint:wrapcheck // the error of git names what failed
}

// trashed counts what this process moved into the trash, for each entry a name of its own.
var trashed atomic.Int64

// toTrash moves path into the trash of the root, in one rename; a path already gone is no error.
func (m *Manager) toTrash(path string) error {
	trash := Trash(m.Paths)
	if err := os.MkdirAll(trash, 0o750); err != nil {
		return fmt.Errorf("trash: %w", err)
	}
	name := strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.Itoa(os.Getpid()) + "-" +
		strconv.FormatInt(trashed.Add(1), 10) + "-" + filepath.Base(path)
	if err := os.Rename(path, filepath.Join(trash, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}

// emptyTrash deletes what the trash holds, logging what it cannot.
func (m *Manager) emptyTrash() {
	if err := EmptyTrash(m.Paths); err != nil {
		m.Log.Warn().Err(err).Msg("the trash is not empty: colony gc empties it")
	}
}

// EmptyTrash deletes what the trash of root holds, what a removal cut short left there too; the
// folders a tool made read only (the modules of Go) are made writable first, and no link is
// followed.
func EmptyTrash(root machine.Paths) error {
	trash := Trash(root)
	entries, err := os.ReadDir(trash)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("trash: %w", err)
	}
	var errs []error
	for _, e := range entries {
		path := filepath.Join(trash, e.Name())
		_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o750) //nolint:gosec // a folder being removed
			}
			return nil
		})
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, fmt.Errorf("trash: %w", err))
		}
	}
	return errors.Join(errs...)
}
