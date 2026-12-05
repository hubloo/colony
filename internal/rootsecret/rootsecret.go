// Package rootsecret keeps the secrets of a root: random bytes in a file of the folder of the
// state of Colony, made once and kept, which their owner alone reads. The fingerprints of the
// results and the URLs of the mocks are keyed with them: a program that does not read the root
// cannot make them.
package rootsecret

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Load reads the secret of size bytes kept in the file name of dir, and makes it the first time:
// random, readable by its owner alone. Two processes making it at once keep the one written
// first: a secret is never replaced once written. A file that is no regular file of size bytes, a
// link among them, is refused with invalid.
func Load(dir, name string, size int, invalid error) ([]byte, error) {
	path := filepath.Join(dir, name)
	if key, err := read(path, size, invalid); !errors.Is(err, fs.ErrNotExist) {
		return key, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("the secret %s: %w", name, err)
	}
	key := make([]byte, size)
	_, _ = rand.Read(key)
	tmp, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return nil, fmt.Errorf("the secret %s: %w", name, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.Write(key)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return nil, fmt.Errorf("the secret %s: %w", name, err)
	}
	// A link fails where a file is already: the secret is never replaced once written.
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("the secret %s: %w", name, err)
	}
	return read(path, size, invalid)
}

func read(path string, size int, invalid error) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("the secret %s: %w", filepath.Base(path), err)
	}
	if !info.Mode().IsRegular() || info.Size() != int64(size) {
		return nil, fmt.Errorf("%w: %s is no file of %d bytes", invalid, path, size)
	}
	if info.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("the secret %s: %w", filepath.Base(path), err)
		}
	}
	key, err := os.ReadFile(path) //nolint:gosec // a secret of the root
	if err != nil {
		return nil, fmt.Errorf("the secret %s: %w", filepath.Base(path), err)
	}
	if len(key) != size {
		return nil, fmt.Errorf("%w: %s is no file of %d bytes", invalid, path, size)
	}
	return key, nil
}
