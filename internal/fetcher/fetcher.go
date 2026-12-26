// Package fetcher runs the fetches of a shared root (docs/shared-root.md) through the clients that
// ask for them. The service holds the credentials of nobody: a client attaches itself, names itself
// in the requests that may need a fetch, and runs those the service asks it, with the credentials
// of its own account. The service waits for each as it would for its own git, holding the lock of
// the repository meanwhile.
package fetcher

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
)

var (
	// ErrNoFetcher is returned for a fetch no client is there to run: the request named none, or
	// one that left.
	ErrNoFetcher = errors.New("NO_FETCHER")
	// ErrFetchFailed is returned for a fetch the client ran, and that failed.
	ErrFetchFailed = errors.New("FETCH_FAILED")
	// ErrUnknownFetch is returned for the end of a fetch nothing waits for.
	ErrUnknownFetch = errors.New("UNKNOWN_FETCH")
)

// Fetch is a fetch a client is asked.
type Fetch struct {
	ID string
	// Clone is the bare clone to fetch from its origin.
	Clone string
}

// Fetchers are the clients attached to the service. The zero value has none.
type Fetchers struct {
	mu       sync.Mutex
	attached map[string]*Attached
	// ends are where the end of each fetch that runs is told.
	ends map[string]chan string
}

// New returns the clients attached to the service: none yet.
func New() *Fetchers { return &Fetchers{} }

// Attached is a client that runs the fetches of the requests that name it, until Close.
type Attached struct {
	// ID is how its requests name it. Only that client knows it: another naming it would have it
	// fetch with the credentials of its account.
	ID string

	asked    chan Fetch
	gone     chan struct{}
	fetchers *Fetchers
}

// Attach adds a client.
func (f *Fetchers) Attach() *Attached {
	a := &Attached{ID: rand.Text(), asked: make(chan Fetch), gone: make(chan struct{}), fetchers: f}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.attached == nil {
		f.attached = map[string]*Attached{}
	}
	f.attached[a.ID] = a
	return a
}

// Asked gives the fetches the client is asked, one by one.
func (a *Attached) Asked() <-chan Fetch { return a.asked }

// Close tells that the client left: what waits for a fetch it runs, or would run, fails. It is
// called once.
func (a *Attached) Close() {
	a.fetchers.mu.Lock()
	defer a.fetchers.mu.Unlock()
	delete(a.fetchers.attached, a.ID)
	close(a.gone)
}

type named struct{}

// Naming is the context of a request that names the client id; "" for one that names none.
func Naming(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, named{}, id)
}

// Fetch has the client the request of ctx names fetch a bare clone, and returns once it did.
func (f *Fetchers) Fetch(ctx context.Context, clone string) error {
	id, _ := ctx.Value(named{}).(string)
	fetch := Fetch{ID: rand.Text(), Clone: clone}
	end := make(chan string, 1)
	f.mu.Lock()
	a := f.attached[id]
	if a == nil {
		f.mu.Unlock()
		return fmt.Errorf("%w: the root is shared, each account fetches for what it asks, and no client is there to fetch %s", ErrNoFetcher, clone)
	}
	if f.ends == nil {
		f.ends = map[string]chan string{}
	}
	f.ends[fetch.ID] = end
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.ends, fetch.ID)
	}()
	select {
	case a.asked <- fetch:
	case <-a.gone:
		return left(clone)
	case <-ctx.Done():
		return fmt.Errorf("fetch %s: %w", clone, ctx.Err())
	}
	select {
	case failure := <-end:
		if failure != "" {
			return fmt.Errorf("%w: %s", ErrFetchFailed, failure)
		}
		return nil
	case <-a.gone:
		return left(clone)
	case <-ctx.Done():
		return fmt.Errorf("fetch %s: %w", clone, ctx.Err())
	}
}

func left(clone string) error {
	return fmt.Errorf("%w: the client that fetched %s left before the end", ErrNoFetcher, clone)
}

// End tells how the fetch id ended: why it failed, or "".
func (f *Fetchers) End(id, failure string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	end, ok := f.ends[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownFetch, id)
	}
	// A second end of the same fetch finds none.
	delete(f.ends, id)
	end <- failure
	return nil
}
