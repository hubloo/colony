package device_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// fakeClient answers the requests of colony device, noting each.
type fakeClient struct {
	requests []device.Request
	answer   string
	err      error
}

func (c *fakeClient) Device(_ context.Context, req device.Request, progress io.Writer) (string, error) {
	c.requests = append(c.requests, req)
	_, _ = io.WriteString(progress, "[colony: working]\n")
	return c.answer, c.err
}

func runDevice(t *testing.T, client device.Client, args ...string) (string, error) {
	t.Helper()
	cmd := device.Command(client, func() (string, error) { return "/work/app", nil })
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestColonyDeviceSendsItsRequestsToTheService(t *testing.T) {
	t.Parallel()
	client := &fakeClient{answer: "done\n"}
	for _, c := range []struct {
		args []string
		want device.Request
	}{
		{[]string{"lease"}, device.Request{Action: device.ActionLease}},
		{[]string{"lease", "pixel"}, device.Request{Action: device.ActionLease, Name: "pixel", Args: []string{}}},
		{[]string{"logs", "pixel", "50"}, device.Request{Action: device.ActionLogs, Name: "pixel", Args: []string{"50"}}},
		{[]string{"location", "iphone", "45.76", "4.83"}, device.Request{Action: device.ActionLocation, Name: "iphone", Args: []string{"45.76", "4.83"}}},
		{[]string{"tap", "Don't", "Allow"}, device.Request{Action: device.ActionTap, Args: []string{"Don't", "Allow"}}},
		{[]string{"swipe", "up", "--on", "pixel"}, device.Request{Action: device.ActionSwipe, Name: "pixel", Args: []string{"up"}}},
		{[]string{"ls"}, device.Request{Action: device.ActionList}},
	} {
		out, err := runDevice(t, client, c.args...)
		require.NoError(t, err, c.args)
		assert.Equal(t, "[colony: working]\ndone\n", out, "what it tells, then its answer")
		got := client.requests[len(client.requests)-1]
		c.want.Dir = "/work/app"
		assert.Equal(t, c.want, got, c.args)
	}
	_, err := runDevice(t, client, "location", "iphone", "45.76")
	require.Error(t, err, "a latitude and a longitude")
}

func TestColonyDeviceEndsWithTheCodeOfTheService(t *testing.T) {
	t.Parallel()
	refused := &cli.ExitError{Code: cli.ExitRefused, Err: device.ErrNotLeased}
	_, err := runDevice(t, &fakeClient{err: refused}, "shot")
	assert.Equal(t, cli.ExitRefused, cli.Code(err))
	require.ErrorIs(t, err, device.ErrNotLeased)

	_, err = runDevice(t, &fakeClient{err: errors.New("connection refused")}, "shot")
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "a service that does not answer is a problem of the Mac")

	cmd := device.Command(&fakeClient{}, func() (string, error) { return "", errors.New("gone") })
	cmd.SetArgs([]string{"ls"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	assert.Equal(t, cli.ExitMachine, cli.Code(cmd.ExecuteContext(t.Context())))
}

func TestTheArgumentsOfColonyDeviceMayStartWithADash(t *testing.T) {
	t.Parallel()
	client := &fakeClient{answer: "done\n"}
	for _, c := range []struct {
		args []string
		want device.Request
	}{
		{[]string{"location", "iphone", "37.77", "-122.42"}, device.Request{Action: device.ActionLocation, Name: "iphone", Args: []string{"37.77", "-122.42"}}},
		{[]string{"location", "iphone", "-33.87", "151.21"}, device.Request{Action: device.ActionLocation, Name: "iphone", Args: []string{"-33.87", "151.21"}}},
		{[]string{"type", "-x"}, device.Request{Action: device.ActionType, Args: []string{"-x"}}},
		{[]string{"type", "--on", "pixel", "-x", "--verbose"}, device.Request{Action: device.ActionType, Name: "pixel", Args: []string{"-x", "--verbose"}}},
		{[]string{"type", "--on=pixel", "--", "--on", "-h"}, device.Request{Action: device.ActionType, Name: "pixel", Args: []string{"--on", "-h"}}},
		{[]string{"swipe", "up", "--on", "pixel"}, device.Request{Action: device.ActionSwipe, Name: "pixel", Args: []string{"up"}}},
		{[]string{"ui"}, device.Request{Action: device.ActionUI, Args: []string{}}},
	} {
		_, err := runDevice(t, client, c.args...)
		require.NoError(t, err, c.args)
		c.want.Dir = "/work/app"
		assert.Equal(t, c.want, client.requests[len(client.requests)-1], c.args)
	}
	sent := len(client.requests)

	help, err := runDevice(t, client, "type", "--help")
	require.NoError(t, err)
	assert.Contains(t, help, "Type text in the field that has the focus")
	assert.Contains(t, help, "--on", "its flag told in its help")
	_, err = runDevice(t, client, "tap", "--on")
	require.ErrorIs(t, err, device.ErrInvalidRequest)
	assert.Equal(t, cli.ExitRefused, cli.Code(err))
	_, err = runDevice(t, client, "swipe", "up", "down")
	assert.Equal(t, cli.ExitRefused, cli.Code(err), "one direction")
	assert.Len(t, client.requests, sent, "nothing sent")
}

// leaving answers once its caller stops following.
type leaving struct{ cancel context.CancelFunc }

func (c leaving) Device(ctx context.Context, _ device.Request, progress io.Writer) (string, error) {
	_, _ = io.WriteString(progress, "[colony: building app-ios]\n")
	c.cancel()
	<-ctx.Done()
	return "", ctx.Err()
}

func TestColonyDeviceStoppedFollowingALeaseLeavesItGoingOn(t *testing.T) {
	t.Parallel()
	for args, want := range map[string]string{
		"lease iphone": "\n[colony: the lease goes on in the service]\n→ colony device lease iphone follows it again\n",
		"reinstall":    "\n[colony: the lease goes on in the service]\n→ colony device reinstall follows it again\n",
		"ui":           "",
	} {
		ctx, cancel := context.WithCancel(t.Context())
		cmd := device.Command(leaving{cancel}, func() (string, error) { return "/work/app", nil })
		cmd.SilenceUsage = true
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(strings.Fields(args))

		err := cmd.ExecuteContext(ctx)

		assert.Equal(t, cli.ExitGaveUp, cli.Code(err), args)
		assert.Equal(t, "[colony: building app-ios]\n"+want, out.String(), args)
	}
}
