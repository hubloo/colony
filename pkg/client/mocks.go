package client

import (
	"context"
	"net/http"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// MockCalls lists the calls of the mocks of the environment whose worktree holds the folder of the
// request, the mock it names or every one, oldest first.
func (c *Client) MockCalls(ctx context.Context, req *colonyv1.ListMockCallsRequest) (*colonyv1.ListMockCallsResponse, error) {
	var resp colonyv1.ListMockCallsResponse
	if err := c.call(ctx, http.MethodPost, "/v1/mocks:calls", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ClearMockCalls forgets the calls of the mocks of the environment whose worktree holds the folder
// of the request, the mock it names or every one, and names them.
func (c *Client) ClearMockCalls(ctx context.Context, req *colonyv1.ClearMockCallsRequest) (*colonyv1.ClearMockCallsResponse, error) {
	var resp colonyv1.ClearMockCallsResponse
	if err := c.call(ctx, http.MethodPost, "/v1/mocks:clear", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
