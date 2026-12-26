package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"google.golang.org/protobuf/proto"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Environments lists the environments of the root, by name.
func (c *Client) Environments(ctx context.Context) ([]*colonyv1.Environment, error) {
	var resp colonyv1.ListEnvironmentsResponse
	if err := c.call(ctx, http.MethodGet, "/v1/environments", nil, &resp); err != nil {
		return nil, err
	}
	return resp.GetEnvironments(), nil
}

// CreateEnvironment makes an environment of a repository the root holds: its worktree on its own
// branch, its install cloned from base/, its ports.
func (c *Client) CreateEnvironment(ctx context.Context, req *colonyv1.CreateEnvironmentRequest) (*colonyv1.Environment, error) {
	var resp colonyv1.CreateEnvironmentResponse
	err := c.fetching(ctx, func(fetcher string) error {
		if fetcher != "" {
			req = proto.CloneOf(req)
			req.Fetcher = fetcher
		}
		return c.call(ctx, http.MethodPost, "/v1/environments", req, &resp)
	})
	if err != nil {
		return nil, err
	}
	return resp.GetEnvironment(), nil
}

// Environment returns an environment by its name.
func (c *Client) Environment(ctx context.Context, name string) (*colonyv1.Environment, error) {
	var resp colonyv1.GetEnvironmentResponse
	if err := c.call(ctx, http.MethodGet, "/v1/environments/"+url.PathEscape(name), nil, &resp); err != nil {
		return nil, err
	}
	return resp.GetEnvironment(), nil
}

// FindEnvironment returns the environment whose worktree holds folder, an absolute path.
func (c *Client) FindEnvironment(ctx context.Context, folder string) (*colonyv1.Environment, error) {
	var resp colonyv1.FindEnvironmentResponse
	if err := c.call(ctx, http.MethodPost, "/v1/environments:find", &colonyv1.FindEnvironmentRequest{Folder: folder}, &resp); err != nil {
		return nil, err
	}
	return resp.GetEnvironment(), nil
}

// RemoveEnvironment removes an environment: its runs stop, its worktree and its branch go. One
// holding work origin lacks is kept, the error saying why (UNCOMMITTED_WORK, UNPUSHED_WORK),
// unless the request discards it, which loses that work.
func (c *Client) RemoveEnvironment(ctx context.Context, req *colonyv1.RemoveEnvironmentRequest) error {
	query := url.Values{}
	if req.GetDiscard() {
		query.Set("discard", "true")
	}
	return c.fetching(ctx, func(fetcher string) error {
		if fetcher == "" {
			fetcher = req.GetFetcher()
		}
		if fetcher != "" {
			query.Set("fetcher", fetcher)
		}
		path := "/v1/environments/" + url.PathEscape(req.GetName())
		if len(query) > 0 {
			path += "?" + query.Encode()
		}
		return c.call(ctx, http.MethodDelete, path, nil, &colonyv1.RemoveEnvironmentResponse{})
	})
}

// AddRepository clones a repository for Colony, bare, from its origin; the service makes its
// base/ once it answered.
func (c *Client) AddRepository(ctx context.Context, req *colonyv1.AddRepositoryRequest) error {
	return c.fetching(ctx, func(fetcher string) error {
		if fetcher != "" {
			req = proto.CloneOf(req)
			req.Fetcher = fetcher
		}
		return c.call(ctx, http.MethodPost, "/v1/repositories", req, &colonyv1.AddRepositoryResponse{})
	})
}

// SyncRepository fetches a repository, owner/name, from its origin, for every environment; the
// service moves its base/ once it answered, when its default branch moved.
func (c *Client) SyncRepository(ctx context.Context, req *colonyv1.SyncRepositoryRequest) error {
	return c.fetching(ctx, func(fetcher string) error {
		if fetcher != "" {
			req = proto.CloneOf(req)
			req.Fetcher = fetcher
		}
		return c.call(ctx, http.MethodPost, "/v1/repositories:sync", req, &colonyv1.SyncRepositoryResponse{})
	})
}

// CollectGarbage removes now what the root no longer needs, or lists it when the request is a dry
// run.
func (c *Client) CollectGarbage(ctx context.Context, req *colonyv1.CollectGarbageRequest) (*colonyv1.CollectGarbageResponse, error) {
	var resp colonyv1.CollectGarbageResponse
	if err := c.call(ctx, http.MethodPost, "/v1/gc", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// DiskUsage says what the root holds, by repository and for the Mac, and the free space of its
// volume.
func (c *Client) DiskUsage(ctx context.Context) (*colonyv1.GetDiskUsageResponse, error) {
	var resp colonyv1.GetDiskUsageResponse
	if err := c.call(ctx, http.MethodGet, "/v1/du", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Database runs an action on the database of the environment whose worktree holds the folder of
// the request, as colony db and colony data do: migrate, reset [scenario], snapshot <name>,
// restore <name>, sql <statement>, data [kind]. Its answer holds what the action gives (result)
// and, apart, what the migrations and the seeds it ran printed (output).
func (c *Client) Database(ctx context.Context, req *colonyv1.AskDatabaseRequest) (*colonyv1.AskDatabaseResponse, error) {
	var resp colonyv1.AskDatabaseResponse
	if err := c.call(ctx, http.MethodPost, "/v1/database", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ExitCode is the exit code of colony an error of the client stands for
// (docs/conventions/go-style.md): the one the service says; else 2 for a request it refused, 3 for
// a wait it gave up, 4 for any other, a problem of the Mac or of the service.
func ExitCode(err error) int {
	apiErr, ok := errors.AsType[*APIError](err)
	switch {
	case err == nil:
		return 0
	case ok && apiErr.ExitCode != 0:
		return apiErr.ExitCode
	case ok && apiErr.Status >= http.StatusBadRequest && apiErr.Status < http.StatusInternalServerError:
		return cli.ExitRefused
	case ok && apiErr.Status == http.StatusGatewayTimeout:
		return cli.ExitGaveUp
	default:
		return cli.ExitMachine
	}
}
