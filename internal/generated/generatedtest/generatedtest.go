// Package generatedtest is the contract every implementation of generated.Store passes.
package generatedtest

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/generated"
)

// Run checks the contract of the stores newStore returns, a new empty one at each call.
func Run(t *testing.T, newStore func(t *testing.T) generated.Store) {
	t.Helper()

	t.Run("reads a workspace that keeps nothing as empty maps", func(t *testing.T) {
		s := newStore(t)

		k, err := s.Read(t.Context(), "core")

		require.NoError(t, err)
		assert.NotNil(t, k.Workspace)
		assert.NotNil(t, k.Envs)
		assert.Empty(t, k.Workspace)
		assert.Empty(t, k.Envs)
	})

	t.Run("keeps what a change leaves, for its workspace alone", func(t *testing.T) {
		s := newStore(t)

		own := generated.Own{
			Created: time.Date(2026, 10, 31, 10, 0, 0, 123456789, time.UTC),
			Values:  map[string]generated.Value{"WEBHOOK_SECRET": {Format: "uuid", Value: "bb"}},
		}
		err := s.Update(t.Context(), "core", func(k *generated.Kept) (bool, error) {
			k.Workspace["DATA_KEY"] = generated.Value{Format: "hex", Bytes: 32, Value: "aa"}
			k.Envs["task-1"] = own
			return true, nil
		})
		require.NoError(t, err)

		k, err := s.Read(t.Context(), "core")
		require.NoError(t, err)
		assert.Equal(t, map[string]generated.Value{"DATA_KEY": {Format: "hex", Bytes: 32, Value: "aa"}}, k.Workspace)
		require.Contains(t, k.Envs, "task-1")
		assert.True(t, own.Created.Equal(k.Envs["task-1"].Created), "when the environment was made, to the nanosecond")
		assert.Equal(t, own.Values, k.Envs["task-1"].Values)
		other, err := s.Read(t.Context(), "shop")
		require.NoError(t, err)
		assert.Empty(t, other.Workspace, "another workspace keeps its own")
	})

	t.Run("keeps nothing of a change that changed nothing or failed", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Update(t.Context(), "core", func(k *generated.Kept) (bool, error) {
			k.Workspace["KEPT"] = generated.Value{Format: "uuid", Value: "kept"}
			return true, nil
		}))
		failed := errors.New("the change failed")

		require.NoError(t, s.Update(t.Context(), "core", func(k *generated.Kept) (bool, error) {
			k.Workspace["UNCHANGED"] = generated.Value{Format: "uuid", Value: "x"}
			return false, nil
		}))
		err := s.Update(t.Context(), "core", func(k *generated.Kept) (bool, error) {
			k.Workspace["FAILED"] = generated.Value{Format: "uuid", Value: "y"}
			return true, failed
		})

		require.ErrorIs(t, err, failed)
		k, err := s.Read(t.Context(), "core")
		require.NoError(t, err)
		assert.Equal(t, map[string]generated.Value{"KEPT": {Format: "uuid", Value: "kept"}}, k.Workspace)
	})

	t.Run("runs the changes of a workspace one at a time", func(t *testing.T) {
		s := newStore(t)
		const changes = 16
		var (
			running, overlapped atomic.Int32
			wg                  sync.WaitGroup
		)
		errs := make(chan error, changes)
		for i := range changes {
			wg.Go(func() {
				errs <- s.Update(t.Context(), "core", func(k *generated.Kept) (bool, error) {
					if running.Add(1) > 1 {
						overlapped.Add(1)
					}
					defer running.Add(-1)
					k.Workspace["V"+strconv.Itoa(i)] = generated.Value{Format: "uuid", Value: strconv.Itoa(i)}
					return true, nil
				})
			})
		}
		wg.Wait()
		close(errs)

		for err := range errs {
			require.NoError(t, err)
		}
		assert.Zero(t, overlapped.Load(), "two changes of a workspace ran at once")
		k, err := s.Read(t.Context(), "core")
		require.NoError(t, err)
		assert.Len(t, k.Workspace, changes, "a change lost another one")
	})
}
