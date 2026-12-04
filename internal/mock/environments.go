package mock

import (
	"context"
	"crypto/subtle"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/vars"
)

// Environment is an environment of the Mac whose mocks the server answers.
type Environment struct {
	// Name and Created, when the environment was made, are what its key is made of.
	Name    string
	Created time.Time
	// Worktree is the folder of its worktree, whose colony.yaml and routes its mocks read.
	Worktree string
}

// Key is the key of the mocks of the environment (Key).
func (e Environment) Key(secret []byte) (string, error) {
	return Key(secret, e.Name, e.Created)
}

// Resolve gives the Routes of a server answering the mocks of the environments list gives, each
// under the key secret makes of it. The environments are listed and the colony.yaml of the one
// found read at each request: a branch changes its mocks at once.
func Resolve(secret []byte, list func(ctx context.Context) ([]Environment, error)) (func(ctx context.Context, key, mock string) (string, string, error), error) {
	if len(secret) == 0 {
		return nil, ErrNoSecret
	}
	return func(ctx context.Context, key, mock string) (string, string, error) {
		envs, err := list(ctx)
		if err != nil {
			return "", "", fmt.Errorf("list the environments: %w", err)
		}
		for _, env := range envs {
			own, err := env.Key(secret)
			if err != nil {
				return "", "", err
			}
			if subtle.ConstantTimeCompare([]byte(own), []byte(key)) == 1 {
				folder, err := Folder(env.Worktree, mock)
				return env.Worktree, folder, err
			}
		}
		return "", "", ErrUnknownMock
	}, nil
}

// Folder gives the folder of the routes of a mock, as the colony.yaml of a worktree declares it
// now. An error never quotes the file: colony validate says what is wrong with it.
func Folder(worktree, mock string) (string, error) {
	f, err := colonyfile.Load(filepath.Join(worktree, colonyfile.FileName))
	if err != nil {
		return "", fmt.Errorf("%w: the %s of the environment does not read (colony validate)", ErrUnknownMock, colonyfile.FileName)
	}
	s, ok := f.Services[mock]
	if !ok || s.Container() {
		return "", fmt.Errorf("%w: %s; the %s of the environment has %s", ErrUnknownMock, mock, colonyfile.FileName, describe(f))
	}
	return s.Routes, nil
}

// Mocks gives the mocks of a file, sorted: the one named, or every one when name is empty. A name
// that is no mock of the file, or a file without mocks, is refused (ErrUnknownMock), naming those
// it has.
func Mocks(f *colonyfile.File, name string) ([]string, error) {
	var names []string
	for _, n := range slices.Sorted(maps.Keys(f.Services)) {
		if !f.Services[n].Container() && (name == "" || name == n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		if name == "" {
			return nil, fmt.Errorf("%w: this repository has no mock", ErrUnknownMock)
		}
		return nil, fmt.Errorf("%w: %q; this repository has %s", ErrUnknownMock, name, describe(f))
	}
	return names, nil
}

// describe names the mocks of a file.
func describe(f *colonyfile.File) string {
	var names []string
	for _, n := range slices.Sorted(maps.Keys(f.Services)) {
		if !f.Services[n].Container() {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return "no mock"
	}
	return "the mocks " + strings.Join(names, ", ")
}

// Values gives ${services.<mock>.url} of every mock of a file, for the environment of key, whose
// mocks the service answers at addr (host:port). base/ reaches no mock: it is never asked for.
func Values(addr, key string, f *colonyfile.File) vars.Values {
	v := vars.Values{}
	for name, s := range f.Services {
		if !s.Container() {
			v["services."+name+".url"] = URL(addr, key, name)
		}
	}
	return v
}

// Prune forgets the calls of the environments that are not among envs: those gone, and those
// made again since under the same name.
func (s *Server) Prune(secret []byte, envs []Environment) error {
	if len(secret) == 0 {
		return ErrNoSecret
	}
	keys := map[string]bool{}
	for _, env := range envs {
		key, err := env.Key(secret)
		if err != nil {
			return err
		}
		keys[key] = true
	}
	s.Retain(func(key string) bool { return keys[key] })
	return nil
}

// RouteProblems reads the routes of the mocks of a file whose repository is at root, as the
// service will: colony validate reports what does not read.
func RouteProblems(root string, f *colonyfile.File) []colonyfile.Problem {
	var problems []colonyfile.Problem
	for _, name := range slices.Sorted(maps.Keys(f.Services)) {
		s := f.Services[name]
		// A routes folder missing or outside the repository is a problem of the file already.
		if s.Container() || s.Routes == "" || !filepath.IsLocal(s.Routes) {
			continue
		}
		if _, err := Load(root, s.Routes); err != nil {
			problems = append(problems, colonyfile.Problem{Path: "services." + name + ".routes", Message: err.Error()})
		}
	}
	return problems
}
