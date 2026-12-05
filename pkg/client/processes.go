package client

import (
	"context"
	"net/http"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// StartProcesses starts a process of the environment whose worktree holds the folder of the
// request, or all those of start: auto without a name, those of its dependencies first, and
// returns them once ready.
func (c *Client) StartProcesses(ctx context.Context, req *colonyv1.StartProcessesRequest) ([]*colonyv1.Process, error) {
	var resp colonyv1.StartProcessesResponse
	if err := c.call(ctx, http.MethodPost, "/v1/processes:start", req, &resp); err != nil {
		return nil, err
	}
	return resp.GetProcesses(), nil
}

// Processes lists the processes the environment of the folder of the request started, by name.
func (c *Client) Processes(ctx context.Context, req *colonyv1.ListProcessesRequest) ([]*colonyv1.Process, error) {
	var resp colonyv1.ListProcessesResponse
	if err := c.call(ctx, http.MethodPost, "/v1/processes:list", req, &resp); err != nil {
		return nil, err
	}
	return resp.GetProcesses(), nil
}

// ProcessLog gives the last lines of the log of a process of the environment of the folder of the
// request; 100 when it asks for none.
func (c *Client) ProcessLog(ctx context.Context, req *colonyv1.GetProcessLogRequest) (string, error) {
	var resp colonyv1.GetProcessLogResponse
	if err := c.call(ctx, http.MethodPost, "/v1/processes:log", req, &resp); err != nil {
		return "", err
	}
	return resp.GetText(), nil
}

// StopProcesses stops a process of the environment of the folder of the request, or all of them
// without a name, and names those it stopped.
func (c *Client) StopProcesses(ctx context.Context, req *colonyv1.StopProcessesRequest) ([]string, error) {
	var resp colonyv1.StopProcessesResponse
	if err := c.call(ctx, http.MethodPost, "/v1/processes:stop", req, &resp); err != nil {
		return nil, err
	}
	return resp.GetStopped(), nil
}
