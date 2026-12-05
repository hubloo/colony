package client_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

func TestDeviceGivesWhatTheActionTellsThenItsEnd(t *testing.T) {
	c, s := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Accepted{Accepted: &colonyv1.DeviceAccepted{Environment: "task_1"}}})
		write(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Output{Output: &colonyv1.DeviceOutput{Text: "booting\n"}}})
		_, _ = w.Write([]byte(`{"from_a_newer_service":{}}` + "\n"))
		write(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_End{End: &colonyv1.DeviceEnd{Text: "iphone: leased\n"}}})
	})
	var out strings.Builder

	end, err := c.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: "/w", Action: "tap", Name: "iphone", Args: []string{"Sign in"}}, &out)

	require.NoError(t, err)
	assert.Equal(t, "booting\n", out.String())
	assert.Equal(t, "iphone: leased\n", end.GetText())
	var sent colonyv1.AskDeviceRequest
	require.NoError(t, protojson.Unmarshal([]byte(s.asked["POST /v1/devices"]), &sent))
	assert.Equal(t, "/w", sent.GetFolder())
	assert.Equal(t, "tap", sent.GetAction())
	assert.Equal(t, "iphone", sent.GetName())
	assert.Equal(t, []string{"Sign in"}, sent.GetArgs())
}

func TestADeviceRefusedEndsWithItsError(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_End{End: &colonyv1.DeviceEnd{
			Error: &colonyv1.Error{Code: "UNKNOWN_DEVICE_PROFILE", Message: "UNKNOWN_DEVICE_PROFILE: pixel"}, ExitCode: 2,
		}}})
	})

	end, err := c.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: "/w", Action: "lease", Name: "pixel"}, nil)

	require.NoError(t, err, "a nil writer writes nowhere")
	assert.Equal(t, "UNKNOWN_DEVICE_PROFILE", end.GetError().GetCode())
	assert.Equal(t, int32(2), end.GetExitCode())
}

func TestADeviceWhoseAnswerEndsEarlyIsLost(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Output{Output: &colonyv1.DeviceOutput{Text: "booting"}}})
	})

	_, err := c.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: "/w", Action: "lease"}, io.Discard)
	require.ErrorIs(t, err, client.ErrServiceLost)

	broken, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{broken\n")) })
	_, err = broken.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: "/w", Action: "lease"}, io.Discard)
	require.ErrorIs(t, err, client.ErrServiceLost)

	refused, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		write(w, &colonyv1.Error{Code: "NOT_FOUND", Message: "no route /v1/devices"})
	})
	_, err = refused.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: "/w", Action: "lease"}, io.Discard)
	require.ErrorContains(t, err, "NOT_FOUND")
}

func TestADeviceWhoseProgressCannotBeWrittenFails(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Output{Output: &colonyv1.DeviceOutput{Text: "x"}}})
	})

	_, err := c.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: "/w", Action: "lease"}, failingWriter{})

	require.ErrorContains(t, err, "write what the action on the device tells")
}

func TestADeviceItsCallerStopsFollowingSaysSo(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Output{Output: &colonyv1.DeviceOutput{Text: "booting"}}})
		cancel()
	})

	_, err := c.Device(ctx, &colonyv1.AskDeviceRequest{Folder: "/w", Action: "lease"}, io.Discard)

	require.ErrorIs(t, err, context.Canceled)
}

func TestARunAsksTheDeviceOfItsProfile(t *testing.T) {
	c, s := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_End{End: &colonyv1.RunEnd{}}})
	})

	_, err := c.Run(t.Context(), client.RunOptions{Folder: "/w", Command: "test:e2e", On: "pixel"}, io.Discard)

	require.NoError(t, err)
	var sent colonyv1.RunCommandRequest
	require.NoError(t, protojson.Unmarshal([]byte(s.asked["POST /v1/runs"]), &sent))
	assert.Equal(t, "pixel", sent.GetOn())
}
