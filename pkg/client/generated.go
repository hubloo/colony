package client

import (
	"context"
	"net/http"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// Generated names the values generated for the environment whose worktree holds the folder of the
// request: those of its workspace, and its own. It never gives a value.
func (c *Client) Generated(ctx context.Context, req *colonyv1.ListGeneratedRequest) (*colonyv1.ListGeneratedResponse, error) {
	var resp colonyv1.ListGeneratedResponse
	if err := c.call(ctx, http.MethodPost, "/v1/generated:list", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RotateGenerated forgets a value, made again at its next need: one the workspace of the request
// shares, or, without a workspace, one the environment of its folder has of its own.
func (c *Client) RotateGenerated(ctx context.Context, req *colonyv1.RotateGeneratedRequest) (*colonyv1.RotateGeneratedResponse, error) {
	var resp colonyv1.RotateGeneratedResponse
	if err := c.call(ctx, http.MethodPost, "/v1/generated:rotate", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
