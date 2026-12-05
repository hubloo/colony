package app_test

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/app"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

func line(w http.ResponseWriter, msg proto.Message) {
	data, _ := protojson.Marshal(msg)
	_, _ = w.Write(append(data, '\n'))
}

func TestColonyDeviceAsksTheService(t *testing.T) {
	var asked string
	c := apitest.ServeHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/version" {
			answer(w, http.StatusOK, &colonyv1.GetVersionResponse{ApiVersions: []string{client.APIVersion}})
			return
		}
		body, _ := io.ReadAll(r.Body)
		asked = string(body)
		var req colonyv1.AskDeviceRequest
		_ = protojson.Unmarshal(body, &req)
		switch req.GetAction() {
		case device.ActionLease:
			line(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Output{Output: &colonyv1.DeviceOutput{Text: "booting\n"}}})
			line(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_End{End: &colonyv1.DeviceEnd{Text: "iphone: leased\n"}}})
		case device.ActionTap:
			line(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_End{End: &colonyv1.DeviceEnd{
				Error: &colonyv1.Error{Code: "NO_ELEMENT", Message: "NO_ELEMENT: OK"}, ExitCode: cli.ExitRefused,
			}}})
		case device.ActionShot:
			line(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_End{End: &colonyv1.DeviceEnd{Error: &colonyv1.Error{Code: "X"}}}})
		default:
			answer(w, http.StatusNotFound, &colonyv1.Error{Code: "NOT_FOUND", Message: "no route"})
		}
	}))
	assert.NotNil(t, app.Devices(), "colony device asks the service of the root of the configuration")
	devices := app.DevicesOf(func() (*client.Client, error) { return c, nil })
	var out strings.Builder

	said, err := devices.Device(t.Context(), device.Request{Dir: "/w", Action: device.ActionLease, Name: "iphone"}, &out)
	require.NoError(t, err)
	assert.Equal(t, "iphone: leased\n", said)
	assert.Equal(t, "booting\n", out.String())
	assert.Contains(t, asked, `"folder":"/w"`)

	_, err = devices.Device(t.Context(), device.Request{Dir: "/w", Action: device.ActionTap, Args: []string{"OK"}}, io.Discard)
	assert.Equal(t, cli.ExitRefused, cli.Code(err), "the exit code the service says")
	require.ErrorContains(t, err, "NO_ELEMENT: OK")
	_, err = devices.Device(t.Context(), device.Request{Dir: "/w", Action: device.ActionShot}, io.Discard)
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
	_, err = devices.Device(t.Context(), device.Request{Dir: "/w", Action: device.ActionUI}, io.Discard)
	assert.Equal(t, cli.ExitRefused, cli.Code(err), "a route the service refuses")

	gone := app.DevicesOf(func() (*client.Client, error) { return nil, errors.New("INVALID_ROOT") })
	_, err = gone.Device(t.Context(), device.Request{Dir: "/w", Action: device.ActionList}, io.Discard)
	require.ErrorContains(t, err, "INVALID_ROOT")
	_, isExit := errors.AsType[*cli.ExitError](err)
	assert.False(t, isExit, "the service not reached: colony device says so")
}

func TestTheServiceLendsItsDevices(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t)}
	start(t, cfg)
	c, err := client.New(client.Options{Root: cfg.Root})
	require.NoError(t, err)
	t.Cleanup(c.Close)
	ctx := t.Context()
	require.NoError(t, c.AddRepository(ctx, &colonyv1.AddRepositoryRequest{Repository: "acme/api", Url: origin(t)}))
	e, err := c.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()

	end, err := c.Device(ctx, &colonyv1.AskDeviceRequest{Folder: dir, Action: device.ActionList}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "no device on this Mac yet: colony device lease makes one\n", end.GetText())
	end, err = c.Device(ctx, &colonyv1.AskDeviceRequest{Folder: dir, Action: device.ActionLease}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "UNKNOWN_DEVICE_PROFILE", end.GetError().GetCode(), "its colony.yaml declares none")
	assert.Equal(t, int32(cli.ExitRefused), end.GetExitCode())

	answer, err := c.Run(ctx, client.RunOptions{Folder: dir, Command: "test", On: "iphone"}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "INVALID_DEVICE_REQUEST", answer.End.GetError().GetCode(), "test runs on no device")
	assert.NoFileExists(t, filepath.Join(cfg.Root, "colony", "devices.json"), "no device made nor asked of a driver")
	require.NoError(t, c.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1"}))
}
