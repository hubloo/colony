// Package user gives git the identity and the credentials of the user of the Mac, as their git
// configuration has them: who commits and signs, their credential helper, their ssh agent. On a
// Mac its user trusts, an agent commits, signs and pushes as that user, as it would without
// Colony.
package user

import (
	"context"

	"github.com/hubloo/colony/internal/git"
)

// NewIdentity returns the identity of the user: no setting in the worktree of an environment, so
// that git takes their name, email and signing from their configuration.
func NewIdentity() git.Identity { return identity{} }

// NewCredentials returns the credentials of the user: no variable, so that git reaches origin
// with their credential helper and their ssh agent.
func NewCredentials() git.Credentials { return credentials{} }

type identity struct{}

func (identity) Settings(context.Context, string) (map[string]string, error) { return nil, nil }

type credentials struct{}

func (credentials) Environ(context.Context, string) ([]string, error) { return nil, nil }
