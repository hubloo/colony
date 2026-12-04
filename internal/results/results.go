// Package results keeps the successes of the commands of Colony, by a key of what they read: a
// command asked again on the same files, in any environment of its repository, gives the result
// of the run it repeats instead of running again.
package results

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/machine"
)

// Store keeps the successes of the commands of the repositories of a root, as
// <dir>/<owner>/<name>/<command>/<key>/{output.log,result.json}.
type Store struct {
	// Dir is the folder of the results (machine.Paths.Results), which no environment reaches:
	// none can forge a success.
	Dir string
	Now func() time.Time
}

// Hit is a success kept: what its run printed, how long it took and when.
type Hit struct {
	Log      []byte
	Duration time.Duration
	At       time.Time
}

const (
	resultFile = "result.json"
	outputFile = "output.log"
)

type meta struct {
	Duration time.Duration `json:"duration"`
	At       time.Time     `json:"at"`
	// Output is the hash of output.log: a result names the output it was written with, so that
	// two runs keeping the same key at once never give the output of one with the result of the
	// other.
	Output string `json:"output"`
}

// dir is the folder of a result, refused (machine.ErrInvalidName) when a part of it would take it
// out of its place: a repository not written owner/name, a command or a key holding a slash.
func (s *Store) dir(repo, name, key string) (string, error) {
	owner, repoName, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("%w: %q, as owner/name", machine.ErrInvalidName, repo)
	}
	command := strings.ReplaceAll(name, ":", "-")
	if err := machine.CheckNames("result", owner, repoName, command, key); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, owner, repoName, command, key), nil
}

// Get gives the success kept under a key, if any: none when its result or its output cannot be
// read whole.
func (s *Store) Get(repo, name, key string) (Hit, bool) {
	dir, err := s.dir(repo, name, key)
	if err != nil {
		return Hit{}, false
	}
	data, err := os.ReadFile(filepath.Join(dir, resultFile)) //nolint:gosec // the results of the root
	if err != nil {
		return Hit{}, false
	}
	var m meta
	if json.Unmarshal(data, &m) != nil {
		return Hit{}, false
	}
	log, err := os.ReadFile(filepath.Join(dir, outputFile)) //nolint:gosec // the results of the root
	if err != nil || hash(log) != m.Output {
		return Hit{}, false
	}
	return Hit{Log: log, Duration: m.Duration, At: m.At}, true
}

// Put keeps a success: its output, then its result, written last so that a half-kept one is never
// read. Each file is written whole under a temporary name of its own, then moved in place.
func (s *Store) Put(repo, name, key string, log []byte, duration time.Duration) error {
	dir, err := s.dir(repo, name, key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("results: %w", err)
	}
	if err := writeFile(filepath.Join(dir, outputFile), log); err != nil {
		return err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	data, err := json.Marshal(meta{Duration: duration, At: now().UTC(), Output: hash(log)})
	if err != nil {
		return fmt.Errorf("results: %w", err)
	}
	return writeFile(filepath.Join(dir, resultFile), data)
}

// writeFile writes data to path whole: into a temporary file of its own beside it, then moved in
// place.
func writeFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("results: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("results: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("results: %w", err)
	}
	return nil
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
