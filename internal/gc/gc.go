// Package gc keeps the root of Colony within bounds (docs/environments.md, Cleanup): the logs,
// artifacts, homes and shims of environments gone, the results of commands and the builds unused,
// the records and worktrees that no longer match, the clones of the repositories maintained, and,
// when the disk runs short, the build folders of the environments idle. It removes nothing outside
// the root, never a file git tracks or does not ignore, never what base/ keeps, never in an
// environment a command or a process runs in; each removal goes through the trash first and is
// logged with what it freed.
package gc

import (
	"context"
	"encoding/json"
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

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
)

// How long what an environment leaves is kept, and the thresholds of the disk.
const (
	KeepLogs    = 7 * 24 * time.Hour
	KeepResults = 14 * 24 * time.Hour
	// EmptyBelow is the free share of the volume under which the build folders of the environments
	// idle are emptied, the oldest first.
	EmptyBelow = 0.30
	// Idle is how long an environment ran no command before its build folders may be emptied.
	Idle = 30 * time.Minute
	// ResultsBelow is the free share under which every result goes, whatever its age.
	ResultsBelow = 0.20
	// FullBelow is the free share under which no new environment is made, unless FullFloor is
	// free: the root shares the volume of the system on most Macs, whose large disks keep room for
	// many environments under a tenth of them.
	FullBelow = 0.10
	// FullFloor is the free space that leaves room for new environments whatever its share.
	FullFloor = 20 << 30
)

// Every is how often the service runs a pass.
const Every = time.Hour

// ErrVolumeFull is returned when the volume has too little free for a new environment.
var ErrVolumeFull = errors.New("VOLUME_FULL")

// Item is what a pass would remove, and why.
type Item struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Bytes  int64  `json:"bytes"`
}

// Collector finds and removes what the root no longer needs.
type Collector struct {
	Paths machine.Paths
	Envs  *env.Manager
	// Busy says whether an environment runs a command or a process, or ran one within Idle; nil
	// takes every environment as busy.
	Busy func(env string) bool
	// Disk is the size and free space of the volume of the root.
	Disk func() (machine.Disk, error)
	Now  func() time.Time
	Log  zerolog.Logger
}

// Pass keeps the root within bounds now: the environments made to match the registry, the clones
// maintained, then what the root no longer needs removed. It answers what it removed, what
// reconcile removed first, and the bytes it freed.
func (c *Collector) Pass(ctx context.Context) ([]Item, int64, error) {
	var errs []error
	reconciled, err := c.Reconcile(ctx, false)
	if err != nil {
		errs = append(errs, err)
	}
	repos, err := c.Envs.AllRepos()
	if err != nil {
		return reconciled, 0, errors.Join(append(errs, err)...)
	}
	for _, repo := range repos {
		if err := c.Envs.Maintain(ctx, repo); err != nil {
			errs = append(errs, fmt.Errorf("maintain %s: %w", repo, err))
		}
	}
	items, err := c.Plan(ctx)
	if err != nil {
		return reconciled, 0, errors.Join(append(errs, err)...)
	}
	freed, err := c.Apply(items)
	if err != nil {
		errs = append(errs, err)
	}
	for _, it := range reconciled {
		freed += it.Bytes
	}
	return append(reconciled, items...), freed, errors.Join(errs...)
}

// Plan lists what a pass removes now.
func (c *Collector) Plan(ctx context.Context) ([]Item, error) {
	records, err := c.Envs.Registry.List()
	if err != nil {
		return nil, err //nolint:wrapcheck // the registry names what failed
	}
	repos, err := c.Envs.AllRepos()
	if err != nil {
		return nil, err //nolint:wrapcheck // names what failed
	}
	live := map[string]bool{}
	for _, rec := range records {
		live[rec.Name] = true
	}
	// What base/ keeps under its name (its home, the dependencies Gradle downloaded for the
	// environments to read; its shims) is never of an environment gone.
	for _, repo := range repos {
		live[env.BaseName(repo)] = true
	}
	now := c.Now()
	var items []Item
	for _, repo := range repos {
		paths, err := env.PathsOf(c.Paths, repo)
		if err != nil {
			return nil, err //nolint:wrapcheck // names what is invalid
		}
		items = append(items, leftOf(paths, "logs", live, now)...)
		items = append(items, leftOf(paths, "artifacts", live, now)...)
		items = append(items, leftOf(paths, "homes", live, now)...)
		items = append(items, shimsLeft(c.Paths, repo, live)...)
	}
	free := c.freeShare()
	resultsBefore, resultsWhy := now.Add(-KeepResults), "a result unused for 14 days"
	if free < ResultsBelow {
		resultsBefore, resultsWhy = now.Add(time.Hour), "a result, the disk short"
	}
	items = append(items, olderThan(c.Paths.Results(), resultsBefore, resultsWhy, 4)...)
	for _, repo := range repos {
		if paths, err := env.PathsOf(c.Paths, repo); err == nil {
			items = append(items, keptBuilds(paths.Builds(), now, free < ResultsBelow)...)
		}
	}
	if free < EmptyBelow {
		items = append(items, c.idleBuilds(ctx, records)...)
	}
	for i := range items {
		items[i].Bytes = size(items[i].Path)
	}
	return items, nil
}

// meta is what the store of the builds keeps beside an output: when it was last used.
type meta struct {
	Used time.Time `json:"used"`
}

// keptBuilds lists the outputs of builds unused for KeepResults; with the disk short, every one
// but the last used of each target, which the next build of an environment likely reuses.
func keptBuilds(root string, now time.Time, short bool) []Item {
	targets, _ := os.ReadDir(root)
	var items []Item
	for _, target := range targets {
		dir := filepath.Join(root, target.Name())
		keys, _ := os.ReadDir(dir)
		type kept struct {
			path string
			used time.Time
		}
		var all []kept
		for _, key := range keys {
			path := filepath.Join(dir, key.Name())
			data, err := os.ReadFile(filepath.Join(path, "meta.json")) //nolint:gosec // the store of the builds, under the root
			var m meta
			if err != nil || json.Unmarshal(data, &m) != nil {
				// A build being kept or a broken one: gone once nothing wrote it for a day.
				if newest(path).Before(now.Add(-24 * time.Hour)) {
					items = append(items, Item{Path: path, Reason: "a build never kept whole"})
				}
				continue
			}
			all = append(all, kept{path, m.Used})
		}
		slices.SortFunc(all, func(a, b kept) int { return b.used.Compare(a.used) })
		for i, k := range all {
			switch {
			case k.used.Before(now.Add(-KeepResults)):
				items = append(items, Item{Path: k.path, Reason: "a build unused for 14 days"})
			case short && i > 0 && k.used.Before(now.Add(-time.Hour)):
				items = append(items, Item{Path: k.path, Reason: "a build but the last used of its target, the disk short"})
			}
		}
	}
	return items
}

// leftOf lists the folders of kind (logs, artifacts, homes) of environments gone, untouched for
// KeepLogs, and the log files of the live ones untouched as long.
func leftOf(paths machine.RepoPaths, kind string, live map[string]bool, now time.Time) []Item {
	root := filepath.Join(paths.Root, kind)
	entries, _ := os.ReadDir(root)
	var items []Item
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if !live[e.Name()] {
			if newest(dir).Before(now.Add(-KeepLogs)) {
				items = append(items, Item{Path: dir, Reason: "the " + kind + " of an environment gone 7 days ago"})
			}
			continue
		}
		if kind == "logs" {
			items = append(items, olderThan(dir, now.Add(-KeepLogs), "a log older than 7 days", 1)...)
		}
	}
	return items
}

// shimsLeft lists the shims of environments gone: Colony writes them again at each command, they
// keep nothing.
func shimsLeft(root machine.Paths, repo env.Repo, live map[string]bool) []Item {
	shims, err := env.ShimsOf(root, repo, "x")
	if err != nil {
		return nil
	}
	dir := filepath.Dir(shims)
	entries, _ := os.ReadDir(dir)
	var items []Item
	for _, e := range entries {
		if !live[e.Name()] {
			items = append(items, Item{Path: filepath.Join(dir, e.Name()), Reason: "the shims of an environment gone"})
		}
	}
	return items
}

// freeShare is the free share of the volume; 1 when it cannot be read.
func (c *Collector) freeShare() float64 {
	disk, ok := c.disk()
	if !ok {
		return 1
	}
	return float64(disk.Free) / float64(disk.Total)
}

// disk measures the volume; false when it cannot be read.
func (c *Collector) disk() (machine.Disk, bool) {
	if c.Disk == nil {
		return machine.Disk{}, false
	}
	disk, err := c.Disk()
	return disk, err == nil && disk.Total > 0
}

// Room refuses a new environment when the volume has less than FullBelow of it free, and less
// than FullFloor.
func (c *Collector) Room() error {
	disk, ok := c.disk()
	if !ok {
		return nil
	}
	if free := float64(disk.Free) / float64(disk.Total); free < FullBelow && disk.Free < FullFloor {
		return fmt.Errorf("%w: %s of the volume of the root of Colony is free (%.0f%%), under %s and %.0f%%: no new environment until colony gc frees it",
			ErrVolumeFull, disk.Free, free*100, colonyfile.Memory(FullFloor), FullBelow*100)
	}
	return nil
}

// Reconcile makes the environments match the registry, and answers what it removed, or would
// remove with dryRun. A record whose worktree is gone, or that a stopped Colony left being made or
// removed, goes with its part of the services (env.Drop, which looks again at the work of one left
// removing). A folder of envs/ no record holds goes when it holds no work (env.CheckWork):
// unlocked first, then moved into the trash under the lock of the registry, the records read
// again, so that an environment being made, recorded before its folder exists, is never taken for
// one; then its clone forgets it. A worktree the clone keeps locked while its folder is gone and no
// record holds it, which a removal cut short leaves, is forgotten.
func (c *Collector) Reconcile(ctx context.Context, dryRun bool) ([]Item, error) {
	records, err := c.Envs.Registry.List()
	if err != nil {
		return nil, err //nolint:wrapcheck // the registry names what failed
	}
	var items []Item
	var errs []error
	now := c.Now()
	for _, rec := range records {
		why := ""
		switch {
		case rec.Unfinished(now):
			why = "the environment " + rec.Name + ", left " + rec.State
		case rec.State == env.StateReady || rec.State == env.StateParked:
			if own := firstOwn(rec); own != "" {
				if _, err := os.Lstat(own); errors.Is(err, fs.ErrNotExist) {
					why = "the environment " + rec.Name + ", its worktree gone"
				}
			}
		}
		if why == "" {
			continue
		}
		item := Item{Path: firstOwn(rec), Reason: why, Bytes: size(firstOwn(rec))}
		if dryRun {
			items = append(items, item)
			continue
		}
		if err := c.Envs.Drop(ctx, rec.Name); err != nil {
			errs = append(errs, err)
			continue
		}
		items = append(items, item)
		c.Log.Info().Str("env", rec.Name).Str("reason", why).Msg("the environment goes")
	}
	repos, err := c.Envs.AllRepos()
	if err != nil {
		return items, errors.Join(append(errs, err)...)
	}
	for _, repo := range repos {
		removed, err := c.strays(ctx, repo, dryRun)
		items = append(items, removed...)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return items, errors.Join(errs...)
}

// strays removes the folders of envs/ of a repository no record holds, but those holding work,
// and has its clone forget the locked worktrees whose folder is gone and no record holds.
func (c *Collector) strays(ctx context.Context, repo env.Repo, dryRun bool) ([]Item, error) {
	paths, err := env.PathsOf(c.Paths, repo)
	if err != nil {
		return nil, err //nolint:wrapcheck // names what is invalid
	}
	missing, err := c.Envs.Missing(ctx, repo)
	if err != nil {
		return nil, err //nolint:wrapcheck // names what failed
	}
	var items []Item
	for _, dir := range missing {
		items = append(items, Item{Path: dir, Reason: "a worktree its clone keeps locked, its folder gone"})
	}
	entries, _ := os.ReadDir(paths.Envs())
	var gone []string
	for _, e := range entries {
		dir := filepath.Join(paths.Envs(), e.Name())
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if known, err := c.known(dir); err != nil || known {
			continue
		}
		// Read outside the lock of the registry: git status is slow on a large worktree.
		if err := c.Envs.CheckWork(ctx, repo, dir); err != nil {
			c.Log.Warn().Err(err).Str("worktree", dir).Msg("a worktree no environment records holds work, or cannot be read: kept")
			continue
		}
		item := Item{Path: dir, Reason: "a worktree no environment records", Bytes: size(dir)}
		if dryRun {
			items = append(items, item)
			continue
		}
		if err := c.Envs.UnlockWorktree(ctx, repo, dir); err != nil {
			return items, err //nolint:wrapcheck // the error of git names what failed
		}
		moved, err := c.trashUnknown(dir)
		if err != nil {
			return items, err
		}
		if moved {
			gone = append(gone, dir)
			items = append(items, item)
			c.Log.Info().Str("worktree", dir).Msg("a worktree no environment records: removed")
		}
	}
	if dryRun || len(gone)+len(missing) == 0 {
		return items, nil
	}
	return items, errors.Join(c.Envs.ForgetWorktrees(ctx, repo, append(gone, missing...)), env.EmptyTrash(c.Paths))
}

// known says whether a record holds the folder dir, by its real path: the root may be named
// through a link (/tmp is /private/tmp on macOS), and a record holds the path it was made under.
func (c *Collector) known(dir string) (bool, error) {
	records, err := c.Envs.Registry.List()
	if err != nil {
		return false, err //nolint:wrapcheck // the registry names what failed
	}
	for _, rec := range records {
		for _, co := range rec.Checkouts {
			if env.SamePath(co.Path, dir) {
				return true, nil
			}
		}
	}
	return false, nil
}

// trashUnknown moves dir into the trash under the lock of the registry when no record holds it,
// read again there; false when one does now.
func (c *Collector) trashUnknown(dir string) (bool, error) {
	unlock, err := c.Envs.Registry.Lock()
	if err != nil {
		return false, err //nolint:wrapcheck // the registry names what failed
	}
	defer unlock()
	if known, err := c.known(dir); err != nil || known {
		return false, err
	}
	if err := c.trash(dir, 0); err != nil {
		return false, err
	}
	return true, nil
}

func firstOwn(rec env.Record) string {
	for _, co := range rec.Checkouts {
		if !co.ReadOnly {
			return co.Path
		}
	}
	return ""
}

// idleBuilds lists the build folders (cleanup.paths of colony.yaml) of the environments idle, the
// oldest first, that git ignores and tracks nothing in.
func (c *Collector) idleBuilds(ctx context.Context, records []env.Record) []Item {
	slices.SortFunc(records, func(a, b env.Record) int { return a.Created.Compare(b.Created) })
	var items []Item
	for _, rec := range records {
		if rec.State != env.StateReady && rec.State != env.StateParked {
			continue
		}
		if c.Busy == nil || c.Busy(rec.Name) {
			continue
		}
		for _, co := range rec.Checkouts {
			if co.ReadOnly {
				continue
			}
			f, err := colonyfile.Load(filepath.Join(co.Path, colonyfile.FileName))
			if err != nil || f.Cleanup == nil {
				continue
			}
			for _, p := range f.Cleanup.Paths {
				matches, _ := filepath.Glob(filepath.Join(co.Path, p))
				for _, m := range matches {
					rel, err := filepath.Rel(co.Path, m)
					if err != nil || !within(co.Path, m) {
						continue
					}
					if ignored, err := c.Envs.Git.Ignored(ctx, co.Path, rel); err == nil && ignored {
						items = append(items, Item{Path: m, Reason: "a build folder of " + rec.Name + ", idle, the disk short"})
					}
				}
			}
		}
	}
	return items
}

// Apply removes the items: each moved into the trash of the root first, so that a removal cut
// short never leaves half a folder where it was, then deleted. It answers the bytes freed.
func (c *Collector) Apply(items []Item) (int64, error) {
	trash := env.Trash(c.Paths)
	var freed int64
	var errs []error
	for i, it := range items {
		if !within(c.Paths.Root, it.Path) || within(trash, it.Path) || filepath.Clean(it.Path) == trash {
			errs = append(errs, fmt.Errorf("gc: %s is not under the root", it.Path))
			continue
		}
		if err := c.trash(it.Path, i); err != nil {
			errs = append(errs, err)
			continue
		}
		freed += it.Bytes
		c.Log.Info().Str("path", it.Path).Str("reason", it.Reason).Int64("bytes", it.Bytes).Msg("removed")
	}
	if err := env.EmptyTrash(c.Paths); err != nil {
		errs = append(errs, err)
	}
	return freed, errors.Join(errs...)
}

// moved counts what this process moved into the trash, for each entry a name of its own.
var moved atomic.Int64

// trash moves path into the trash of the root; one already gone is no error.
func (c *Collector) trash(path string, i int) error {
	trash := env.Trash(c.Paths)
	if err := os.MkdirAll(trash, 0o750); err != nil {
		return fmt.Errorf("gc: %w", err)
	}
	name := "gc-" + strconv.FormatInt(c.Now().UnixNano(), 36) + "-" + strconv.Itoa(os.Getpid()) + "-" +
		strconv.FormatInt(moved.Add(1), 10) + "-" + strconv.Itoa(i)
	if err := os.Rename(path, filepath.Join(trash, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("gc: %w", err)
	}
	return nil
}

// olderThan lists the entries depth levels under root not modified since before, the newest of
// what they hold counting for a folder.
func olderThan(root string, before time.Time, reason string, depth int) []Item {
	var items []Item
	var walk func(dir string, level int)
	walk = func(dir string, level int) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if level < depth && e.IsDir() {
				walk(p, level+1)
				continue
			}
			if newest(p).Before(before) {
				items = append(items, Item{Path: p, Reason: reason})
			}
		}
	}
	walk(root, 1)
	return items
}

// newest is when anything in path was last modified.
func newest(path string) time.Time {
	var latest time.Time
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // what cannot be read counts for nothing
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		return nil
	})
	return latest
}

// DiskOf measures the volume of the root.
func DiskOf(root machine.Paths) func() (machine.Disk, error) {
	return func() (machine.Disk, error) { return machine.DiskOf(root.Root) }
}

// Size is the bytes of the files under path, links not followed.
func Size(path string) int64 { return size(path) }

func size(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func within(root, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}
