// Package files keeps the registry of the environments in files: a JSON file per record in one
// folder, each written whole through a rename, and a file lock that serializes the changes of
// every process working on the root.
package files

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/hubloo/colony/internal/env"
)

// NewRegistry returns the registry of the records in dir, made at the first change.
func NewRegistry(dir string) env.Registry { return &registry{dir: dir} }

type registry struct {
	dir string
}

func (r *registry) Lock() (func(), error) {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(r.dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("registry lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a file descriptor fits an int
		_ = f.Close()
		return nil, fmt.Errorf("registry lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:gosec // a file descriptor fits an int
		_ = f.Close()
	}, nil
}

func (r *registry) path(name string) string { return filepath.Join(r.dir, name+".json") }

func (r *registry) Load(name string) (env.Record, error) {
	if err := env.ValidName(name); err != nil {
		return env.Record{}, err
	}
	data, err := os.ReadFile(r.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return env.Record{}, fmt.Errorf("%w: %s", env.ErrEnvNotFound, name)
	}
	if err != nil {
		return env.Record{}, fmt.Errorf("read %s: %w", name, err)
	}
	var rec env.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return env.Record{}, fmt.Errorf("decode %s: %w", name, err)
	}
	return rec, nil
}

func (r *registry) Save(rec env.Record) error {
	if err := env.ValidName(rec.Name); err != nil {
		return err
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return fmt.Errorf("registry: %w", err)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", rec.Name, err)
	}
	tmp := r.path(rec.Name) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", rec.Name, err)
	}
	if err := os.Rename(tmp, r.path(rec.Name)); err != nil {
		return fmt.Errorf("move %s: %w", rec.Name, err)
	}
	return nil
}

func (r *registry) Delete(name string) error {
	if err := env.ValidName(name); err != nil {
		return err
	}
	if err := os.Remove(r.path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete %s: %w", name, err)
	}
	return nil
}

func (r *registry) List() ([]env.Record, error) {
	entries, err := os.ReadDir(r.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	var records []env.Record
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		rec, err := r.Load(name)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}
