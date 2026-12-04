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

// Inside gives the path of rel in root when neither it nor a folder between them is a link.
func Inside(root, rel string) (string, error) {
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || !filepath.IsLocal(clean) {
		return "", fmt.Errorf("%w: %s", ErrUnsafeOutput, rel)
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
