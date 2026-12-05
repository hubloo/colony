package app

import (
	"context"
	"errors"
	"io"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Devices is the client of the devices of the service, for colony device: the client of the
// service is opened for each request, starting the service when it does not run.
func Devices() device.Client { return devicesOf(Client) }

// devicesOf is the client of the devices of the service open reaches.
func devicesOf(open func() (*client.Client, error)) device.Client { return devicesClient{open: open} }

type devicesClient struct {
	open func() (*client.Client, error)
}

// Device writes what the action tells as it goes to progress, then gives what it says; an action
// the service refuses or that fails is a *cli.ExitError with the exit code the service says.
func (d devicesClient) Device(ctx context.Context, req device.Request, progress io.Writer) (string, error) {
	c, err := d.open()
	if err != nil {
		return "", err
	}
	defer c.Close()
	end, err := c.Device(ctx, &colonyv1.AskDeviceRequest{Folder: req.Dir, Action: req.Action, Name: req.Name, Args: req.Args}, progress)
	if _, refused := errors.AsType[*client.APIError](err); refused {
		return "", &cli.ExitError{Code: client.ExitCode(err), Err: err}
	}
	if err != nil {
		return "", err //nolint:wrapcheck // the service did not answer, as it says
	}
	if e := end.GetError(); e != nil {
		code := int(end.GetExitCode())
		if code == 0 {
			code = cli.ExitMachine
		}
		return "", &cli.ExitError{Code: code, Err: errors.New(e.GetMessage())}
	}
	return end.GetText(), nil
}
