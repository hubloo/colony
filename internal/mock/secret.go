package mock

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// SecretFile is the name of the secret the keys of the mocks are made with, in the folder of the
// state of Colony.
const SecretFile = "mocks.secret"

// secretSize is the size of a secret, that of the hash it keys.
const secretSize = sha256.Size

// ErrInvalidSecret is returned for a secret file that is not one.
var ErrInvalidSecret = errors.New("INVALID_MOCK_SECRET")

// LoadSecret reads the secret of the keys of the mocks kept in dir, the folder of the state of
// Colony, and makes it the first time: random, readable by its owner alone, and kept, so that the
// URLs of the mocks stay those the commands were given across the starts of the service. Two
// services making it at once keep the one written first.
func LoadSecret(dir string) ([]byte, error) {
	path := filepath.Join(dir, SecretFile)
	if s, err := readSecret(path); !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("mocks secret: %w", err)
	}
	key := make([]byte, secretSize)
	_, _ = rand.Read(key)
	tmp, err := os.CreateTemp(dir, "."+SecretFile+"-")
	if err != nil {
		return nil, fmt.Errorf("mocks secret: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.Write(key)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return nil, fmt.Errorf("mocks secret: %w", err)
	}
	// A link fails where a file is already: the secret is never replaced once written.
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("mocks secret: %w", err)
	}
	return readSecret(path)
}

func readSecret(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("mocks secret: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != secretSize {
		return nil, fmt.Errorf("%w: %s is no file of %d bytes", ErrInvalidSecret, path, secretSize)
	}
	if info.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("mocks secret: %w", err)
		}
	}
	key, err := os.ReadFile(path) //nolint:gosec // the secret of the root
	if err != nil {
		return nil, fmt.Errorf("mocks secret: %w", err)
	}
	if len(key) != secretSize {
		return nil, fmt.Errorf("%w: %s is no file of %d bytes", ErrInvalidSecret, path, secretSize)
	}
	return key, nil
}
