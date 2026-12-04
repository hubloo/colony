// Package transporttest is the contract every Transport passes.
package transporttest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/transport"
)

// Subject is a transport and the way a client reaches its listeners.
type Subject struct {
	Transport transport.Transport
	// Client returns a client that reaches the listeners of Transport, and the URL of their root.
	Client func(t *testing.T) (*http.Client, string)
}

// Run runs the contract against the subjects open returns, each one new.
func Run(t *testing.T, open func(t *testing.T) Subject) {
	t.Helper()

	t.Run("serves HTTP on the listener it opens", func(t *testing.T) {
		s := open(t)
		serve(t, listen(t, s.Transport), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "pong")
		}))
		client, root := s.Client(t)

		status, body := get(t, client, root+"/v1/version")

		assert.Equal(t, http.StatusOK, status)
		assert.Equal(t, "pong", body)
	})

	t.Run("names where it listens", func(t *testing.T) {
		assert.NotEmpty(t, open(t).Transport.Address())
	})

	t.Run("serves requests at once", func(t *testing.T) {
		s := open(t)
		serve(t, listen(t, s.Transport), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		client, root := s.Client(t)
		const requests = 8
		statuses := make([]int, requests)
		errs := make([]error, requests)
		var wg sync.WaitGroup
		for i := range requests {
			wg.Go(func() { statuses[i], _, errs[i] = do(t.Context(), client, root+"/") })
		}
		wg.Wait()

		require.NoError(t, errors.Join(errs...))
		for _, status := range statuses {
			assert.Equal(t, http.StatusNoContent, status)
		}
	})

	t.Run("streams an answer as it is written", func(t *testing.T) {
		s := open(t)
		next := make(chan struct{})
		serve(t, listen(t, s.Transport), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, line := range []string{"first\n", "second\n"} {
				_, _ = io.WriteString(w, line)
				_ = http.NewResponseController(w).Flush()
				select {
				case <-next:
				case <-r.Context().Done():
					return
				}
			}
		}))
		client, root := s.Client(t)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, root+"/", nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		first := make([]byte, len("first\n"))
		_, err = io.ReadFull(resp.Body, first)
		require.NoError(t, err)
		assert.Equal(t, "first\n", string(first), "the first line arrives before the answer ends")
		close(next)
		rest, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, "second\n", string(rest))
	})

	t.Run("stops accepting once its listener is closed", func(t *testing.T) {
		s := open(t)
		ln := listen(t, s.Transport)
		client, root := s.Client(t)
		require.NoError(t, ln.Close())
		client.Timeout = 5 * time.Second

		_, _, err := do(t.Context(), client, root+"/")

		require.Error(t, err)
	})

	t.Run("listens again once its listener is closed", func(t *testing.T) {
		s := open(t)
		require.NoError(t, listen(t, s.Transport).Close())

		serve(t, listen(t, s.Transport), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		client, root := s.Client(t)
		status, _ := get(t, client, root+"/")

		assert.Equal(t, http.StatusNoContent, status)
	})
}

func listen(t *testing.T, tr transport.Transport) net.Listener {
	t.Helper()
	ln, err := tr.Listen(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// serve serves handler on ln until the end of the test.
func serve(t *testing.T, ln net.Listener, handler http.Handler) {
	t.Helper()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Errorf("serve: %v", err)
		}
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
}

func get(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	status, body, err := do(t.Context(), client, url)
	require.NoError(t, err)
	return status, body
}

// do sends a GET to url and reads the answer, for a goroutine of a test, where require cannot stop
// it.
func do(ctx context.Context, client *http.Client, url string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", fmt.Errorf("make a request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("send a request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", fmt.Errorf("read an answer: %w", err)
	}
	return resp.StatusCode, string(body), nil
}
