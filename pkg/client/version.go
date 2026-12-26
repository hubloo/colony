package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// versionPath is the route of the version, which a client reads before anything else.
const versionPath = "/v1/version"

// Version returns the version of the service and the versions of the API it serves. From a
// service that does not serve the API of this client, it returns that version along with an error
// wrapping ErrIncompatibleAPI.
func (c *Client) Version(ctx context.Context) (*colonyv1.GetVersionResponse, error) {
	resp, err := c.request(ctx, http.MethodGet, versionPath)
	if apiErr, ok := errors.AsType[*APIError](err); ok && apiErr.Status == http.StatusNotFound {
		return nil, fmt.Errorf("%w: the service on %s does not tell its version (%w)", ErrIncompatibleAPI, c.paths.Socket(), err)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var version colonyv1.GetVersionResponse
	if err := readMessage(resp, &version); err != nil {
		return nil, err
	}
	if !slices.Contains(version.GetApiVersions(), APIVersion) {
		return &version, fmt.Errorf("%w: the service on %s runs colony %s, which serves the API %s, and this client speaks %s: update the older of the two",
			ErrIncompatibleAPI, c.paths.Socket(), version.GetVersion(), describeAPIs(version.GetApiVersions()), APIVersion)
	}
	c.mu.Lock()
	c.checked, c.shared = true, version.GetShared()
	c.mu.Unlock()
	return &version, nil
}

// checkAPI reads the version of the service once, before the first request of the client, and
// again once it started the service or a hello told that the service started again; it refuses an
// API the client does not speak.
func (c *Client) checkAPI(ctx context.Context) error {
	c.mu.Lock()
	checked := c.checked
	c.mu.Unlock()
	if checked {
		return nil
	}
	_, err := c.Version(ctx)
	return err
}

// restarted records when the service whose hello the client reads started, and tells whether the
// client knew of an earlier start: the service started again since, maybe another colony.
func (c *Client) restarted(started time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	again := !c.started.IsZero() && !c.started.Equal(started)
	c.started = started
	if again {
		c.checked = false
	}
	return again
}

func describeAPIs(versions []string) string {
	if len(versions) == 0 {
		return "of no version"
	}
	return strings.Join(versions, ", ")
}
