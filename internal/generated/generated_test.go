package generated_test

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/generated/generatedtest"
)

// memory is a store of the values in memory, for the tests of the domain.
type memory struct {
	mu   sync.Mutex
	kept map[string]generated.Kept
}

func newMemory() *memory {
	return &memory{kept: map[string]generated.Kept{}}
}

func (m *memory) Read(_ context.Context, workspace string) (generated.Kept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clone(m.kept[workspace]), nil
}

func (m *memory) Update(_ context.Context, workspace string, change func(*generated.Kept) (bool, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := clone(m.kept[workspace])
	changed, err := change(&k)
	if err == nil && changed {
		m.kept[workspace] = k
	}
	return err
}

func clone(k generated.Kept) generated.Kept {
	out := generated.Kept{Workspace: maps.Clone(k.Workspace), Envs: map[string]generated.Own{}}
	if out.Workspace == nil {
		out.Workspace = map[string]generated.Value{}
	}
	for env, own := range k.Envs {
		out.Envs[env] = generated.Own{Created: own.Created, Values: maps.Clone(own.Values)}
	}
	return out
}

// made is when the environments of the tests were made.
var made = time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)

// env is an environment of the tests, made at made.
func env(name string) generated.Environment {
	return generated.Environment{Name: name, Created: made}
}

func TestTheStoreOfTheTestsPassesTheContract(t *testing.T) {
	generatedtest.Run(t, func(*testing.T) generated.Store { return newMemory() })
}

func TestTheFormats(t *testing.T) {
	t.Parallel()
	v, err := generated.Make(colonyfile.Generated{Format: "hex", Bytes: 32})
	require.NoError(t, err)
	b, err := hex.DecodeString(v)
	require.NoError(t, err)
	assert.Len(t, b, 32)
	v, err = generated.Make(colonyfile.Generated{Format: "base64", Bytes: 32})
	require.NoError(t, err)
	b, err = base64.StdEncoding.DecodeString(v)
	require.NoError(t, err)
	assert.Len(t, b, 32)
	v, err = generated.Make(colonyfile.Generated{Format: "base64url", Bytes: 16})
	require.NoError(t, err)
	assert.NotContains(t, v, "=")
	b, err = base64.RawURLEncoding.DecodeString(v)
	require.NoError(t, err)
	assert.Len(t, b, 16)
	v, err = generated.Make(colonyfile.Generated{Format: "password", Length: 24})
	require.NoError(t, err)
	assert.Regexp(t, `^[A-HJ-NP-Za-km-z2-9]{24}$`, v)
	v, err = generated.Make(colonyfile.Generated{Format: "uuid"})
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, v)
	for _, format := range []string{"ec-p256-pem", "rsa-2048-pem"} {
		v, err = generated.Make(colonyfile.Generated{Format: format})
		require.NoError(t, err)
		block, _ := pem.Decode([]byte(v))
		require.NotNil(t, block, format)
		_, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		require.NoError(t, err, format)
	}
	_, err = generated.Make(colonyfile.Generated{Format: "zip"})
	require.ErrorIs(t, err, generated.ErrUnknownFormat)
}

func TestAValueIsMadeWithinTheBoundsOfValidate(t *testing.T) {
	t.Parallel()
	for _, g := range []colonyfile.Generated{
		{Format: "hex", Bytes: 1 << 30},
		{Format: "base64", Bytes: colonyfile.MaxGeneratedBytes + 1},
		{Format: "base64url", Bytes: 0},
		{Format: "hex", Bytes: -1},
		{Format: "password", Length: colonyfile.MaxGeneratedLength + 1},
		{Format: "password", Length: colonyfile.MinGenerated - 1},
	} {
		_, err := generated.Make(g)
		require.ErrorIs(t, err, generated.ErrOutOfBounds, g)
	}
}

func TestValuesAreSharedByAWorkspaceOrKeptForAnEnvironment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newMemory()
	asked := map[string]colonyfile.Generated{
		"DATA_KEY":       {Format: "hex", Bytes: 32},
		"WEBHOOK_SECRET": {Format: "base64", Bytes: 32, Scope: "env"},
	}
	one, err := generated.Values(ctx, s, "core", env("task-1"), asked)
	require.NoError(t, err)
	two, err := generated.Values(ctx, s, "core", env("task-2"), asked)
	require.NoError(t, err)
	assert.Len(t, one["generated.DATA_KEY"], 64)
	assert.Equal(t, one["generated.DATA_KEY"], two["generated.DATA_KEY"], "one value per workspace: the seeds read it in every copy")
	assert.NotEqual(t, one["generated.WEBHOOK_SECRET"], two["generated.WEBHOOK_SECRET"], "scope env: one per environment")
	again, err := generated.Values(ctx, s, "core", env("task-1"), asked)
	require.NoError(t, err)
	assert.Equal(t, one, again, "kept")
	other, err := generated.Values(ctx, s, "shop", env("task-1"), asked)
	require.NoError(t, err)
	assert.NotEqual(t, one["generated.DATA_KEY"], other["generated.DATA_KEY"], "another workspace, another value")

	_, err = generated.Values(ctx, s, "core", env("task-1"), map[string]colonyfile.Generated{"DATA_KEY": {Format: "base64", Bytes: 32}})
	require.ErrorIs(t, err, generated.ErrConflict, "the same name in two formats")
	assert.Equal(t, "GENERATED_CONFLICT: DATA_KEY is hex of 32 bytes in a repository of core, base64 of 32 bytes in this one", err.Error())
	assert.NotContains(t, err.Error(), one["generated.DATA_KEY"], "never a value")

	names, err := generated.List(ctx, s, "core")
	require.NoError(t, err)
	assert.Equal(t, generated.Names{
		Shared: []string{"DATA_KEY"},
		Envs:   map[string][]string{"task-1": {"WEBHOOK_SECRET"}, "task-2": {"WEBHOOK_SECRET"}},
	}, names)

	_, err = generated.RotateEnv(ctx, s, "core", env("task-1"), "DATA_KEY")
	require.ErrorIs(t, err, generated.ErrShared, "an environment never rotates what its workspace shares alone")
	assert.Contains(t, err.Error(), "colony generated rotate --workspace core DATA_KEY")
	rotated, err := generated.RotateEnv(ctx, s, "core", env("task-1"), "WEBHOOK_SECRET")
	require.NoError(t, err)
	assert.True(t, rotated)
	names, err = generated.List(ctx, s, "core")
	require.NoError(t, err)
	assert.NotContains(t, names.Envs, "task-1", "an environment left with nothing of its own is not listed")
	afterEnv, err := generated.Values(ctx, s, "core", env("task-1"), asked)
	require.NoError(t, err)
	assert.NotEqual(t, one["generated.WEBHOOK_SECRET"], afterEnv["generated.WEBHOOK_SECRET"])
	kept, err := generated.Values(ctx, s, "core", env("task-2"), asked)
	require.NoError(t, err)
	assert.Equal(t, two["generated.WEBHOOK_SECRET"], kept["generated.WEBHOOK_SECRET"], "another environment keeps its own")

	rotated, err = generated.RotateWorkspace(ctx, s, "core", "DATA_KEY")
	require.NoError(t, err)
	assert.True(t, rotated)
	fresh, err := generated.Values(ctx, s, "core", env("task-1"), asked)
	require.NoError(t, err)
	assert.NotEqual(t, one["generated.DATA_KEY"], fresh["generated.DATA_KEY"])
	rotated, err = generated.RotateWorkspace(ctx, s, "core", "NOPE")
	require.NoError(t, err)
	assert.False(t, rotated)
	rotated, err = generated.RotateEnv(ctx, s, "core", env("task-1"), "NOPE")
	require.NoError(t, err)
	assert.False(t, rotated)

	require.NoError(t, generated.Forget(ctx, s, "core", generated.Environment{Name: "task-2", Created: made.Add(-time.Hour)}))
	names, err = generated.List(ctx, s, "core")
	require.NoError(t, err)
	assert.Contains(t, names.Envs, "task-2", "those of an environment made since under the name are kept")
	require.NoError(t, generated.Forget(ctx, s, "core", env("task-2")))
	names, err = generated.List(ctx, s, "core")
	require.NoError(t, err)
	assert.NotContains(t, names.Envs, "task-2")
	require.NoError(t, generated.Forget(ctx, s, "core", env("task-9")))
	empty, err := generated.Values(ctx, s, "core", env("task-1"), nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestAValueThatCannotBeMadeKeepsNothing(t *testing.T) {
	t.Parallel()
	s := newMemory()

	_, err := generated.Values(t.Context(), s, "core", env("task-1"), map[string]colonyfile.Generated{
		"A_KEY":   {Format: "hex", Bytes: 16},
		"Z_WRONG": {Format: "zip"},
	})

	require.ErrorIs(t, err, generated.ErrUnknownFormat)
	assert.Contains(t, err.Error(), "Z_WRONG")
	names, err := generated.List(t.Context(), s, "core")
	require.NoError(t, err)
	assert.Empty(t, names.Shared, "the values made before it are not kept either")
}

// broken is a store whose disk is gone.
type broken struct{ err error }

func (b broken) Read(context.Context, string) (generated.Kept, error) {
	return generated.Kept{}, b.err
}

func (b broken) Update(context.Context, string, func(*generated.Kept) (bool, error)) error {
	return b.err
}

func TestTheErrorsOfTheStoreAreTold(t *testing.T) {
	t.Parallel()
	gone := errors.New("the disk is gone")
	s := broken{err: gone}
	ctx := t.Context()

	_, err := generated.Values(ctx, s, "core", env("task-1"), map[string]colonyfile.Generated{"A_KEY": {Format: "uuid"}})
	require.ErrorIs(t, err, gone)
	_, err = generated.List(ctx, s, "core")
	require.ErrorIs(t, err, gone)
	_, err = generated.RotateEnv(ctx, s, "core", env("task-1"), "A_KEY")
	require.ErrorIs(t, err, gone)
	_, err = generated.RotateWorkspace(ctx, s, "core", "A_KEY")
	require.ErrorIs(t, err, gone)
	require.ErrorIs(t, generated.Forget(ctx, s, "core", env("task-1")), gone)
	_, _, err = generated.NamesOf(ctx, s, "core", env("task-1"))
	require.ErrorIs(t, err, gone)
}

func TestTheNamesAnEnvironmentReaches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newMemory()
	asked := map[string]colonyfile.Generated{
		"DATA_KEY": {Format: "hex", Bytes: 32}, "OTP_SEED": {Format: "uuid", Scope: "env"}, "WEBHOOK_SECRET": {Format: "uuid", Scope: "env"},
	}
	_, err := generated.Values(ctx, s, "core", env("task-1"), asked)
	require.NoError(t, err)

	shared, own, err := generated.NamesOf(ctx, s, "core", env("task-1"))
	require.NoError(t, err)
	assert.Equal(t, []string{"DATA_KEY"}, shared)
	assert.Equal(t, []string{"OTP_SEED", "WEBHOOK_SECRET"}, own)

	_, own, err = generated.NamesOf(ctx, s, "core", generated.Environment{Name: "task-1", Created: made.Add(time.Hour)})
	require.NoError(t, err)
	assert.Empty(t, own, "an environment made again under the name has none of the values of the one before")
	shared, own, err = generated.NamesOf(ctx, s, "shop", env("task-1"))
	require.NoError(t, err)
	assert.Empty(t, shared)
	assert.Empty(t, own)
}

func TestAFormatComparesTheSizeItReadsAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newMemory()

	one, err := generated.Values(ctx, s, "core", env("task-1"), map[string]colonyfile.Generated{
		"REQUEST_ID": {Format: "uuid", Bytes: 32},
		"ADMIN":      {Format: "password", Length: 24, Bytes: 16},
	})
	require.NoError(t, err)
	two, err := generated.Values(ctx, s, "core", env("task-1"), map[string]colonyfile.Generated{
		"REQUEST_ID": {Format: "uuid"},
		"ADMIN":      {Format: "password", Length: 24},
	})

	require.NoError(t, err, "a size a format does not read is no other format")
	assert.Equal(t, one, two)
	_, err = generated.Values(ctx, s, "core", env("task-1"), map[string]colonyfile.Generated{"ADMIN": {Format: "password", Length: 32}})
	require.ErrorIs(t, err, generated.ErrConflict, "the size it reads is")
}

func TestAnEnvironmentMadeAgainHasValuesOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newMemory()
	asked := map[string]colonyfile.Generated{
		"DATA_KEY":       {Format: "hex", Bytes: 32},
		"WEBHOOK_SECRET": {Format: "base64", Bytes: 32, Scope: "env"},
	}
	before, err := generated.Values(ctx, s, "core", env("task-1"), asked)
	require.NoError(t, err)
	again := generated.Environment{Name: "task-1", Created: made.Add(time.Hour)}

	after, err := generated.Values(ctx, s, "core", again, asked)
	require.NoError(t, err)

	assert.NotEqual(t, before["generated.WEBHOOK_SECRET"], after["generated.WEBHOOK_SECRET"], "nothing of the one before of the same name")
	assert.Equal(t, before["generated.DATA_KEY"], after["generated.DATA_KEY"], "what the workspace shares stays")
	kept, err := generated.Values(ctx, s, "core", again, asked)
	require.NoError(t, err)
	assert.Equal(t, after, kept)
	rotated, err := generated.RotateEnv(ctx, s, "core", env("task-1"), "WEBHOOK_SECRET")
	require.NoError(t, err)
	assert.False(t, rotated, "the environment before has nothing left to rotate")
	rotated, err = generated.RotateEnv(ctx, s, "core", again, "WEBHOOK_SECRET")
	require.NoError(t, err)
	assert.True(t, rotated)
}
