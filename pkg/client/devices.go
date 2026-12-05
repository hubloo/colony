package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// Device runs an action of colony device for the environment whose worktree holds the folder of
// the request: what the action tells as it goes (the boot of a device, the build of its app) goes
// to out as it comes, nil writing it nowhere; its end says what it gives, or why it failed (its
// error and the exit code of colony it stands for). An action asked of a service that went away
// before its end gives ErrServiceLost.
func (c *Client) Device(ctx context.Context, req *colonyv1.AskDeviceRequest, out io.Writer) (*colonyv1.DeviceEnd, error) {
	if out == nil {
		out = io.Discard
	}
	if err := c.checkAPI(ctx); err != nil {
		return nil, err
	}
	resp, err := c.requestWith(ctx, http.MethodPost, "/v1/devices", req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	lines := newLines(resp.Body)
	for {
		var f colonyv1.AskDeviceResponse
		if err := lines.next(&f); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("follow the action on the device: %w", ctxErr)
			}
			if errors.Is(err, io.EOF) || lost(err) {
				return nil, fmt.Errorf("%w: the service went away before the action on the device ended", ErrServiceLost)
			}
			return nil, fmt.Errorf("%w: %w", ErrServiceLost, err)
		}
		switch {
		case f.GetOutput() != nil:
			if _, err := io.WriteString(out, f.GetOutput().GetText()); err != nil {
				return nil, fmt.Errorf("write what the action on the device tells: %w", err)
			}
		case f.GetEnd() != nil:
			return f.GetEnd(), nil
		}
	}
}
