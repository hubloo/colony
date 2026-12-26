package client

import (
	"context"
	"fmt"
	"net/http"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// fetching calls ask, which sends a request the service may need a fetch for. On a shared root, it
// runs meanwhile, with the credentials of this account, the fetches the service asks for that
// request, which ask gives the name of this client (fetcher); "" when the service fetches itself, or
// when this client cannot.
func (c *Client) fetching(ctx context.Context, ask func(fetcher string) error) error {
	if err := c.checkAPI(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	shared := c.shared
	c.mu.Unlock()
	if !shared || c.fetch == nil {
		return ask("")
	}
	ctx, leave := context.WithCancel(ctx)
	defer leave()
	resp, err := c.request(ctx, http.MethodGet, "/v1/fetches")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	asked := newLines(resp.Body)
	var first colonyv1.WatchFetchesResponse
	if err := asked.next(&first); err != nil {
		return fmt.Errorf("%w: watch the fetches of the service: %w", ErrServiceLost, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The service sees this client leave when it asks nothing more.
		defer leave()
		c.runFetches(ctx, asked)
	}()
	err = ask(first.GetFetcher().GetId())
	leave()
	<-done
	return err
}

// runFetches runs the fetches the service asks, one after the other, until the stream ends or it
// cannot tell the service how one ended.
func (c *Client) runFetches(ctx context.Context, asked *lines) {
	for {
		var frame colonyv1.WatchFetchesResponse
		if err := asked.next(&frame); err != nil {
			return
		}
		fetch := frame.GetFetch()
		if fetch == nil {
			continue
		}
		end := &colonyv1.EndFetchRequest{Id: fetch.GetId()}
		if err := c.fetch(ctx, fetch.GetClone()); err != nil {
			end.Error = err.Error()
		}
		if err := c.call(ctx, http.MethodPost, "/v1/fetches:end", end, &colonyv1.EndFetchResponse{}); err != nil {
			return
		}
	}
}
