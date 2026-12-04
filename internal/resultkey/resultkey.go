// Package resultkey computes the key of the results of a command: everything its success depends
// on, so that a success is given again only to a command that would read the same. The key holds
// colony.yaml, the command and its arguments, the toolchains it runs on as they are found, a keyed
// fingerprint of the variables its caller passes (never their values), the files it reads, and the
// system of the Mac.
package resultkey

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

// version changes every key when what a key holds changes.
const version = "colony-results-v1"

// Input is what a key is made of besides the files.
type Input struct {
	// File is the content of colony.yaml: the command, its variables, the toolchains and the
	// services as declared, the same in every environment.
	File []byte
	Name string
	Args []string
	// Toolchains are the versions of the toolchains the command runs on, as they are found.
	Toolchains map[string]string
	// Passed are the fingerprints of the variables the caller passes (Secret.Passed).
	Passed []string
	// Extra are other parts of the key (the changed files a step of check is given).
	Extra []string
	// Trusted is a run of base/, whose results and those of the environments are never given to
	// one another: what an environment ran never reaches what base/ gives the others.
	Trusted bool
}

// Key hashes in, the system of the Mac, and the content of each file of files (a hash by path, as
// worktree.Files gives them) that match keeps, every one when match is nil. The values of an
// environment (its ports, its name) are not in it: the environments of a repository share their
// results.
func Key(in Input, files map[string]string, match func(path string) bool) string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, p := range parts {
			_, _ = fmt.Fprintf(h, "%d:%s\n", len(p), p)
		}
	}
	trust := "environment"
	if in.Trusted {
		trust = "trusted"
	}
	write(version, runtime.GOOS, runtime.GOARCH, trust, string(in.File), in.Name)
	write(in.Args...)
	write("--")
	for _, name := range slices.Sorted(maps.Keys(in.Toolchains)) {
		write(name, in.Toolchains[name])
	}
	write("--")
	write(slices.Sorted(slices.Values(in.Passed))...)
	write("--")
	write(in.Extra...)
	write("--")
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if match != nil && !match(path) {
			continue
		}
		write(path, files[path])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SecretFile is the name of the secret of the fingerprints, in the folder of the state of Colony.
const SecretFile = "results.secret"

// secretSize is the size of a secret, that of the hash it keys.
const secretSize = sha256.Size

// ErrInvalidSecret is returned for a secret file that is not one.
var ErrInvalidSecret = errors.New("INVALID_RESULTS_SECRET")

// Secret keys the fingerprints of the variables a caller passes: the key of a result holds no
// value, and a fingerprint tells nothing of it to whoever reads the results without the secret.
type Secret struct {
	key []byte
}

// IsZero says whether the secret is none: loaded from no file.
func (s Secret) IsZero() bool { return len(s.key) == 0 }

// String hides the secret from whatever prints it.
func (Secret) String() string { return "[secret]" }

// GoString hides the secret from %#v.
func (Secret) GoString() string { return "[secret]" }

// LoadSecret reads the secret of the root kept in dir, the folder of the state of Colony, and
// makes it the first time: random, readable by its owner alone. Two services making it at once
// keep the one written first.
func LoadSecret(dir string) (Secret, error) {
	path := filepath.Join(dir, SecretFile)
	if s, err := readSecret(path); !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Secret{}, fmt.Errorf("results secret: %w", err)
	}
	key := make([]byte, secretSize)
	_, _ = rand.Read(key)
	tmp, err := os.CreateTemp(dir, "."+SecretFile+"-")
	if err != nil {
		return Secret{}, fmt.Errorf("results secret: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.Write(key)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return Secret{}, fmt.Errorf("results secret: %w", err)
	}
	// A link fails where a file is already: the secret is never replaced once written.
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return Secret{}, fmt.Errorf("results secret: %w", err)
	}
	return readSecret(path)
}

func readSecret(path string) (Secret, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Secret{}, fmt.Errorf("results secret: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != secretSize {
		return Secret{}, fmt.Errorf("%w: %s is no file of %d bytes", ErrInvalidSecret, path, secretSize)
	}
	if info.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return Secret{}, fmt.Errorf("results secret: %w", err)
		}
	}
	key, err := os.ReadFile(path) //nolint:gosec // the secret of the root
	if err != nil {
		return Secret{}, fmt.Errorf("results secret: %w", err)
	}
	if len(key) != secretSize {
		return Secret{}, fmt.Errorf("%w: %s is no file of %d bytes", ErrInvalidSecret, path, secretSize)
	}
	return Secret{key: key}, nil
}

// Passed are the fingerprints of the variables of names a caller passes, values holding those it
// has: NAME=<keyed hash of its value>, or NAME alone for one it has not.
func (s Secret) Passed(names []string, values map[string]string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		value, ok := values[name]
		if !ok {
			out = append(out, name)
			continue
		}
		mac := hmac.New(sha256.New, s.key)
		_, _ = mac.Write([]byte(name))
		_, _ = mac.Write([]byte{0})
		_, _ = mac.Write([]byte(value))
		out = append(out, name+"="+hex.EncodeToString(mac.Sum(nil)))
	}
	return out
}
