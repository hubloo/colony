// Package build keeps the outputs of the targets base/ builds, by the key of what they were built
// from: an environment asking the same key clones the output instead of building again. Only
// base/, built by Colony from the default branch, keeps any: what an environment built is its own.
package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/machine"
)

// Store keeps the outputs of the targets of a repository: <dir>/<target>/<key>/.
type Store struct {
	// Dir is the folder of the builds of the repository (machine.RepoPaths.Builds).
	Dir    string
	Cloner cloner.Cloner
	Now    func() time.Time
}

// Meta says when a kept output was built and last used.
type Meta struct {
	Built time.Time `json:"built"`
	Used  time.Time `json:"used"`
}

const (
	metaFile   = "meta.json"
	outputName = "output"
)

// ErrNoOutput is returned when a build succeeded without making its output.
var ErrNoOutput = errors.New("BUILD_WITHOUT_OUTPUT")

// ErrUnsafeOutput is returned when the output of a build is a link, or under one.
var ErrUnsafeOutput = errors.New("BUILD_OUTPUT_THROUGH_A_LINK")

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// dir is the folder of the output of a target for a key, refused (machine.ErrInvalidName) when
// either would take it out of its place.
func (s *Store) dir(target, key string) (string, error) {
	if err := machine.CheckNames("build", target, key); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, target, key), nil
}

// Lookup gives the output kept for a key and when it was built, noting it used; false when none
// is kept whole.
func (s *Store) Lookup(target, key string) (string, Meta, bool) {
	dir, err := s.dir(target, key)
	if err != nil {
		return "", Meta{}, false
	}
	var m Meta
	if !readMeta(filepath.Join(dir, metaFile), &m) {
		return "", Meta{}, false
	}
	m.Used = s.now().UTC()
	_ = writeMeta(dir, m)
	return filepath.Join(dir, outputName), m, true
}

func readMeta(path string, m *Meta) bool {
	data, err := os.ReadFile(path) //nolint:gosec // the builds of the root
	return err == nil && json.Unmarshal(data, m) == nil
}

// writeMeta writes the meta of a kept output whole: a reader never sees half of it, which would
// make it build again what is kept.
func writeMeta(dir string, m Meta) error {
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode %s: %w", metaFile, err)
	}
	tmp, err := os.CreateTemp(dir, "."+metaFile+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", metaFile, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", metaFile, err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, metaFile)); err != nil {
		return fmt.Errorf("write %s: %w", metaFile, err)
	}
	return nil
}

// Put keeps the output at rel in the worktree root under a key: cloned into a folder apart, then
// moved in whole, so that a half-kept one is never read; a key kept already stays, never
// overwritten. The output and the folders above it in the worktree must be no links: nothing
// outside is ever kept.
func (s *Store) Put(ctx context.Context, target, key, root, rel string) error {
	src, err := Inside(root, rel)
	if err != nil {
		return err
	}
	dir, err := s.dir(target, key)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, metaFile)); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o750); err != nil {
		return fmt.Errorf("build %s: %w", target, err)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".put-")
	if err != nil {
		return fmt.Errorf("build %s: %w", target, err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := s.Cloner.Clone(ctx, src, filepath.Join(tmp, outputName)); err != nil {
		return fmt.Errorf("build %s: %w", target, err)
	}
	now := s.now().UTC()
	if err := writeMeta(tmp, Meta{Built: now, Used: now}); err != nil {
		return fmt.Errorf("build %s: %w", target, err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		// Another run kept the key meanwhile: its output stays.
		if _, statErr := os.Stat(filepath.Join(dir, metaFile)); statErr == nil {
			return nil
		}
		return fmt.Errorf("build %s: %w", target, err)
	}
	return nil
}

// Inside gives the path of rel in root when neither it nor a folder between them is a link. An
// output is a file or a folder of the worktree, never the worktree itself.
func Inside(root, rel string) (string, error) {
	clean, err := local(rel)
	if err != nil {
		return "", err
	}
	path := root
	for part := range strings.SplitSeq(clean, string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return "", fmt.Errorf("%w: %s", ErrNoOutput, rel)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s", ErrUnsafeOutput, rel)
		}
	}
	return path, nil
}

// Clear removes the output at rel of the worktree root, before a build makes it again or a clone
// takes its place. The worktree is written by its agents: rel and the folders above it are never
// at its root nor links (ErrUnsafeOutput), and the removal goes through the folder of the worktree,
// which never leads out of it, even through a link put in its way once checked.
func Clear(root, rel string) error {
	clean, err := place(root, rel)
	if err != nil {
		return err
	}
	return removeIn(root, clean)
}

// removeIn removes clean, a path of the worktree root, through its folder.
func removeIn(root, clean string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open the worktree: %w", err)
	}
	defer func() { _ = r.Close() }()
	if err := r.RemoveAll(clean); err != nil {
		return fmt.Errorf("remove %s: %w", clean, err)
	}
	return nil
}

// Replace puts a clone of src at rel of the worktree root, in place of what is there (Clear): src
// is cloned into a folder apart under scratch, on the volume of the worktree, then moved in by the
// folder that holds rel, opened through the folder of the worktree. Nothing of it lands out of the
// worktree, even through a link put in its way once checked.
func Replace(ctx context.Context, c cloner.Cloner, src, root, rel, scratch string) error {
	if err := Clear(root, rel); err != nil {
		return err
	}
	clean, _ := local(rel)
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return fmt.Errorf("clone %s: %w", rel, err)
	}
	tmp, err := os.MkdirTemp(scratch, ".clone-")
	if err != nil {
		return fmt.Errorf("clone %s: %w", rel, err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	cloned := filepath.Join(tmp, outputName)
	if err := c.Clone(ctx, src, cloned); err != nil {
		return fmt.Errorf("clone %s: %w", rel, err)
	}
	return moveIn(root, clean, cloned)
}

// moveIn moves cloned, out of the worktree root, to clean in it, by the folder that holds clean,
// made and opened through the folder of the worktree.
func moveIn(root, clean, cloned string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open the worktree: %w", err)
	}
	defer func() { _ = r.Close() }()
	if err := r.MkdirAll(filepath.Dir(clean), 0o750); err != nil {
		return fmt.Errorf("clone %s: %w", clean, err)
	}
	parent, err := r.Open(filepath.Dir(clean))
	if err != nil {
		return fmt.Errorf("clone %s: %w", clean, err)
	}
	defer func() { _ = parent.Close() }()
	//nolint:gosec // a file descriptor fits an int
	if err := unix.Renameat(unix.AT_FDCWD, cloned, int(parent.Fd()), filepath.Base(clean)); err != nil {
		return fmt.Errorf("clone %s: %w", clean, &os.LinkError{Op: "renameat", Old: cloned, New: clean, Err: err})
	}
	return nil
}

// place is rel cleaned, when none of the folders between root and it that exist is a link; the
// output itself, which goes, may be one.
func place(root, rel string) (string, error) {
	clean, err := local(rel)
	if err != nil {
		return "", err
	}
	path := root
	for part := range strings.SplitSeq(filepath.Dir(clean), string(filepath.Separator)) {
		if part == "." {
			break
		}
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("%w: %s", ErrUnsafeOutput, rel)
		}
	}
	return clean, nil
}

// local is rel cleaned, refused when it is not a path inside a folder (absolute, out of it, or the
// folder itself).
func local(rel string) (string, error) {
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || !filepath.IsLocal(clean) || clean == "." {
		return "", fmt.Errorf("%w: %s", ErrUnsafeOutput, rel)
	}
	return clean, nil
}
