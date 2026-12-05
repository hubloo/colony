// Package generated makes and keeps the values a colony.yaml asks Colony to generate (generated:):
// keys and passwords of environments, never a value of production. A value is made at its first
// need, one per workspace of the Mac by default, which every repository naming it shares (the
// seeds of a database encrypt and sign with it, so that every copy of a template stays readable),
// or one per environment (scope: env), forgotten with it. A Store keeps them on the Mac, out of the
// worktrees: a value reaches a command through its env alone, and Colony never prints one.
package generated

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/vars"
)

var (
	// ErrConflict is returned when two repositories of a workspace ask the same name in two
	// formats.
	ErrConflict = errors.New("GENERATED_CONFLICT")
	// ErrOutOfBounds is returned for a value beyond the bounds colony validate checks.
	ErrOutOfBounds = errors.New("GENERATED_OUT_OF_BOUNDS")
	// ErrUnknownFormat is returned for a format Colony does not make.
	ErrUnknownFormat = errors.New("UNKNOWN_GENERATED_FORMAT")
	// ErrShared is returned when an environment rotates a value its workspace shares.
	ErrShared = errors.New("GENERATED_SHARED")
	// ErrUnknown is returned when a value to rotate is not made: never asked, or rotated already.
	ErrUnknown = errors.New("UNKNOWN_GENERATED")
)

// ScopeEnv is the scope of a value each environment has of its own.
const ScopeEnv = "env"

// Environment is an environment the values are made for: its name, and when it was made, which
// tells it from an environment of the same name made before it.
type Environment struct {
	Name    string
	Created time.Time
}

// Value is a value made, and how it was made.
type Value struct {
	Format string `json:"format"`
	Bytes  int    `json:"bytes,omitempty"`
	Length int    `json:"length,omitempty"`
	Value  string `json:"value"`
}

// Own are the values an environment has of its own, and when that environment was made: those of
// an environment of the same name made before are not its own.
type Own struct {
	Created time.Time        `json:"created"`
	Values  map[string]Value `json:"values"`
}

// Kept are the values of a workspace: those its environments share, and those each environment
// has of its own, by the name of the environment.
type Kept struct {
	Workspace map[string]Value `json:"workspace"`
	Envs      map[string]Own   `json:"envs"`
}

// Store keeps the values of the workspaces of the Mac.
type Store interface {
	// Read gives the values a workspace keeps; one that keeps none has empty maps.
	Read(ctx context.Context, workspace string) (Kept, error)
	// Update changes the values of a workspace with change, beside which no other Update of that
	// workspace runs, in this process or another one. What change leaves is kept when it returns
	// true; nothing is when it returns false or fails.
	Update(ctx context.Context, workspace string, change func(*Kept) (bool, error)) error
}

// Values gives ${generated.<NAME>} of an environment of a workspace for the values its file asks,
// each made the first time it is asked. A name the workspace keeps in another format is refused
// (ErrConflict): the repositories of a workspace naming a value share it. The values an
// environment of the same name made before had of its own are not given: they are made anew.
func Values(ctx context.Context, s Store, workspace string, env Environment, asked map[string]colonyfile.Generated) (vars.Values, error) {
	out := vars.Values{}
	if len(asked) == 0 {
		return out, nil
	}
	err := s.Update(ctx, workspace, func(k *Kept) (bool, error) {
		changed := false
		for _, name := range slices.Sorted(maps.Keys(asked)) {
			g := asked[name]
			kept := k.Workspace
			if g.Scope == ScopeEnv {
				own, ok := k.Envs[env.Name]
				if !ok || !own.Created.Equal(env.Created) {
					own = Own{Created: env.Created}
					changed = true
				}
				if own.Values == nil {
					own.Values = map[string]Value{}
				}
				k.Envs[env.Name] = own
				kept = own.Values
			}
			want := sized(g)
			v, ok := kept[name]
			if ok && (v.Format != want.Format || v.Bytes != want.Bytes || v.Length != want.Length) {
				return false, fmt.Errorf("%w: %s is %s in a repository of %s, %s in this one", ErrConflict, name, describe(v), workspace, describe(want))
			}
			if !ok {
				made, err := Make(g)
				if err != nil {
					return false, fmt.Errorf("generate %s: %w", name, err)
				}
				want.Value = made
				v = want
				kept[name] = v
				changed = true
			}
			out["generated."+name] = v.Value
		}
		return changed, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// sized is how a value of g is made: its format, and the size that format reads alone, so that
// a size given to a format that has none never tells two values apart.
func sized(g colonyfile.Generated) Value {
	v := Value{Format: g.Format}
	switch g.Format {
	case "hex", "base64", "base64url":
		v.Bytes = g.Bytes
	case "password":
		v.Length = g.Length
	}
	return v
}

// describe says how a value is made, never the value.
func describe(v Value) string {
	switch {
	case v.Bytes > 0:
		return fmt.Sprintf("%s of %d bytes", v.Format, v.Bytes)
	case v.Length > 0:
		return fmt.Sprintf("%s of %d characters", v.Format, v.Length)
	}
	return v.Format
}

// Names are the names of the values of a workspace, never a value.
type Names struct {
	// Shared are those its environments share.
	Shared []string
	// Envs are those each environment has of its own, by environment.
	Envs map[string][]string
}

// List gives the names of the values a workspace keeps, sorted.
func List(ctx context.Context, s Store, workspace string) (Names, error) {
	k, err := s.Read(ctx, workspace)
	if err != nil {
		return Names{}, err
	}
	names := Names{Shared: slices.Sorted(maps.Keys(k.Workspace)), Envs: map[string][]string{}}
	for env, own := range k.Envs {
		if len(own.Values) > 0 {
			names.Envs[env] = slices.Sorted(maps.Keys(own.Values))
		}
	}
	return names, nil
}

// NamesOf gives the names of the values an environment of a workspace reaches, sorted: those the
// workspace shares, and its own; never a value. The values an environment of the same name made
// before had of its own are not its own.
func NamesOf(ctx context.Context, s Store, workspace string, env Environment) (shared, own []string, err error) {
	k, err := s.Read(ctx, workspace)
	if err != nil {
		return nil, nil, err
	}
	if o, ok := k.Envs[env.Name]; ok && o.Created.Equal(env.Created) {
		own = slices.Sorted(maps.Keys(o.Values))
	}
	return slices.Sorted(maps.Keys(k.Workspace)), own, nil
}

// RotateEnv forgets a value an environment has of its own (scope: env), made again at its next
// need, and says whether there was one. One its workspace shares is refused (ErrShared): rotating
// it is rotating it for every environment, RotateWorkspace.
func RotateEnv(ctx context.Context, s Store, workspace string, env Environment, name string) (bool, error) {
	found := false
	err := s.Update(ctx, workspace, func(k *Kept) (bool, error) {
		own, ok := k.Envs[env.Name]
		if _, has := own.Values[name]; !ok || !has || !own.Created.Equal(env.Created) {
			if _, shared := k.Workspace[name]; shared {
				return false, fmt.Errorf("%w: %s is shared by the environments of %s: rotate it for every one of them "+
					"(colony generated rotate --workspace %s %s)", ErrShared, name, workspace, workspace, name)
			}
			return false, nil
		}
		delete(own.Values, name)
		if len(own.Values) == 0 {
			delete(k.Envs, env.Name)
		}
		found = true
		return true, nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// RotateWorkspace forgets a value the environments of a workspace share, made again at its next
// need, and says whether there was one. The databases seeded with the old value keep it until they
// are made again.
func RotateWorkspace(ctx context.Context, s Store, workspace, name string) (bool, error) {
	found := false
	err := s.Update(ctx, workspace, func(k *Kept) (bool, error) {
		if _, found = k.Workspace[name]; found {
			delete(k.Workspace, name)
		}
		return found, nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// Forget removes the values of an environment gone, by its name and when it was made: those of an
// environment made since under the same name are its own, and kept.
func Forget(ctx context.Context, s Store, workspace string, env Environment) error {
	err := s.Update(ctx, workspace, func(k *Kept) (bool, error) {
		if own, ok := k.Envs[env.Name]; !ok || !own.Created.Equal(env.Created) {
			return false, nil
		}
		delete(k.Envs, env.Name)
		return true, nil
	})
	if err != nil {
		return err
	}
	return nil
}
