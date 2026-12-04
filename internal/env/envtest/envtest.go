// Package envtest is the contract suite of env.Registry: every implementation runs it.
package envtest

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
)

// RunRegistry runs the contract of env.Registry on the empty registries newRegistry gives.
func RunRegistry(t *testing.T, newRegistry func(t *testing.T) env.Registry) {
	t.Helper()
	t.Run("a record saved is loaded as it was", func(t *testing.T) {
		t.Parallel()
		r := newRegistry(t)
		records, err := r.List()
		require.NoError(t, err)
		assert.Empty(t, records, "a new registry holds nothing")

		rec := env.Record{
			Name: "task_1", Created: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), Workspace: "shop",
			Checkouts:   []env.Checkout{{Repo: "acme/api", Path: "/root/repos/acme/api/envs/task_1", Branch: "colony/task_1", Start: "abc"}},
			Block:       env.FirstPort,
			Ports:       map[string]int{"http": env.FirstPort},
			Redis:       1,
			State:       env.StateReady,
			Since:       time.Date(2026, 12, 4, 9, 0, 1, 0, time.UTC),
			Installed:   "k1",
			Provisioned: []env.Provisioned{{Service: "db", Type: "postgres", Name: "t_task_1"}},
		}
		require.NoError(t, r.Save(rec))
		loaded, err := r.Load("task_1")
		require.NoError(t, err)
		assert.Equal(t, rec, loaded)

		rec.State = env.StateRemoving
		require.NoError(t, r.Save(rec), "saved again, whole")
		loaded, err = r.Load("task_1")
		require.NoError(t, err)
		assert.Equal(t, env.StateRemoving, loaded.State)
	})

	t.Run("records are listed by name", func(t *testing.T) {
		t.Parallel()
		r := newRegistry(t)
		for _, name := range []string{"task_b", "task_a", "task_c"} {
			require.NoError(t, r.Save(env.Record{Name: name}))
		}
		records, err := r.List()
		require.NoError(t, err)
		var names []string
		for _, rec := range records {
			names = append(names, rec.Name)
		}
		assert.Equal(t, []string{"task_a", "task_b", "task_c"}, names)
	})

	t.Run("a record deleted is gone, twice is no error", func(t *testing.T) {
		t.Parallel()
		r := newRegistry(t)
		require.NoError(t, r.Save(env.Record{Name: "task_1"}))
		require.NoError(t, r.Delete("task_1"))
		require.NoError(t, r.Delete("task_1"))
		_, err := r.Load("task_1")
		require.ErrorIs(t, err, env.ErrEnvNotFound)
	})

	t.Run("a name no environment can have is refused", func(t *testing.T) {
		t.Parallel()
		r := newRegistry(t)
		for _, name := range []string{"../x", "Bad Name", "", "x/y"} {
			require.ErrorIs(t, r.Save(env.Record{Name: name}), env.ErrInvalidName, name)
			_, err := r.Load(name)
			require.ErrorIs(t, err, env.ErrInvalidName, name)
			require.ErrorIs(t, r.Delete(name), env.ErrInvalidName, name)
		}
	})

	t.Run("the lock serializes the changes", func(t *testing.T) {
		t.Parallel()
		r := newRegistry(t)
		var mu sync.Mutex
		inside, most := 0, 0
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for range 8 {
			wg.Go(func() {
				unlock, err := r.Lock()
				if err != nil {
					errs <- err
					return
				}
				mu.Lock()
				inside++
				most = max(most, inside)
				mu.Unlock()
				runtime.Gosched()
				mu.Lock()
				inside--
				mu.Unlock()
				unlock()
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		assert.Equal(t, 1, most, "one holder at a time")
	})
}
