package api_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const deviceFile = `version: 1
ports: [metro]
metro: { framework: expo, cpu: 1, memory: 1g }
app:
  id: { ios: com.example.app }
  ios: { build: make ios, key: echo k1, output: build/App.app, cpu: 1, memory: 1g }
devices:
  iphone: { platform: ios, model: iPhone 17, runtime: iOS 26.1 }
commands:
  test: { run: "echo testing", cpu: 1, memory: 1g }
  test:e2e: { run: 'echo "on $COLONY_DEVICE"', devices: [iphone], cpu: 1, memory: 1g }
  check: [test]
`

// devices answers each action with what the test sets: what it tells as it goes, written in pieces
// that cut a character in two, then its answer or its error.
type devices struct {
	device.Devices

	mu       sync.Mutex
	err      error
	profiles []string
	waits    []time.Duration
}

func (d *devices) Do(_ context.Context, e device.Environment, _ *colonyfile.File, req device.Request, out io.Writer) (string, error) {
	d.mu.Lock()
	err := d.err
	d.waits = append(d.waits, req.Wait)
	d.mu.Unlock()
	_, _ = out.Write([]byte("booting " + e.Name + " caf\xc3"))
	_, _ = out.Write([]byte("\xa9\n"))
	if err != nil {
		return "", err
	}
	return req.Action + " " + req.Name + ": done\n", nil
}

func (d *devices) LeaseForRun(_ context.Context, _ device.Environment, _ *colonyfile.File, _ io.Writer, profile string) ([]string, func(bool, io.Writer), error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.profiles = append(d.profiles, profile)
	return []string{"COLONY_DEVICE=serial-1"}, func(bool, io.Writer) {}, nil
}

func (d *devices) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
}

func TestAnActionOnADeviceStreamsWhatItTellsThenItsEnd(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": deviceFile})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()
	d := &devices{}
	s.Jobs.SetDevices(d)

	resp := raw(t, s.Client, http.MethodPost, "/v1/devices", "", []byte(`{"folder":"`+dir+`","action":"lease","name":"iphone","wait":"2s"}`))

	assert.Equal(t, api.ContentTypeStream, resp.Header.Get("Content-Type"))
	var lines []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	require.Len(t, lines, 4)
	assert.JSONEq(t, `{"accepted":{"environment":"task_1"}}`, lines[0])
	assert.JSONEq(t, `{"output":{"text":"booting task_1 caf"}}`, lines[1], "a character cut short waits for its end")
	assert.JSONEq(t, `{"output":{"text":"é\n"}}`, lines[2])
	var end colonyv1.AskDeviceResponse
	require.NoError(t, protojson.Unmarshal([]byte(lines[3]), &end))
	assert.Equal(t, "lease iphone: done\n", end.GetEnd().GetText())
	assert.Nil(t, end.GetEnd().GetError())
	d.mu.Lock()
	assert.Equal(t, []time.Duration{2 * time.Second}, d.waits, "how long the request follows a lease")
	d.mu.Unlock()

	var out strings.Builder
	answer, err := s.Client.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: dir, Action: "shot"}, &out)
	require.NoError(t, err)
	assert.Equal(t, "shot : done\n", answer.GetText())
	assert.Equal(t, "booting task_1 café\n", out.String())
}

func TestAnActionOnADeviceEndsWithTheExitCodeOfItsError(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": deviceFile})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()
	ask := func(folder string) *colonyv1.DeviceEnd {
		t.Helper()
		end, err := s.Client.Device(t.Context(), &colonyv1.AskDeviceRequest{Folder: folder, Action: "lease"}, io.Discard)
		require.NoError(t, err)
		return end
	}

	end := ask(dir)
	assert.Equal(t, "NO_DEVICES", end.GetError().GetCode(), "a service lending no devices")
	assert.Equal(t, int32(cli.ExitRefused), end.GetExitCode())

	d := &devices{}
	s.Jobs.SetDevices(d)
	end = ask(t.TempDir())
	assert.Equal(t, "ENV_NOT_FOUND", end.GetError().GetCode())
	assert.Equal(t, int32(cli.ExitRefused), end.GetExitCode())
	for err, want := range map[error]int{
		fmt.Errorf("%w: iphone did not boot", device.ErrBroken):        cli.ExitMachine,
		fmt.Errorf("%w: OK", device.ErrNoElement):                      cli.ExitRefused,
		fmt.Errorf("lease: %w: 30m", device.ErrWaitedTooLong):          cli.ExitGaveUp,
		fmt.Errorf("%w: app-ios exited 65", run.ErrBuildFailed):        cli.ExitFailed,
		fmt.Errorf("%w: colony.yaml has no app", device.ErrNotLeased):  cli.ExitRefused,
		errors.New("xcrun simctl install: exit status 1"):              cli.ExitFailed,
		fmt.Errorf("%w: iphone: still being leased", device.ErrGoesOn): cli.ExitGaveUp,
	} {
		d.fail(err)
		end = ask(dir)
		assert.Equal(t, int32(want), end.GetExitCode(), err)
		assert.Equal(t, err.Error(), end.GetError().GetMessage())
		assert.Empty(t, end.GetText())
	}
}

func TestARunAsksTheDeviceItsRequestNames(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": deviceFile})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	d := &devices{}
	s.Jobs.SetDevices(d)
	var out strings.Builder

	answer, err := s.Client.Run(t.Context(), client.RunOptions{Folder: e.GetCheckouts()[0].GetPath(), Command: "test:e2e", On: "iphone", Wait: time.Minute}, &out)

	require.NoError(t, err)
	assert.Zero(t, answer.End.GetExitCode(), out.String())
	assert.Contains(t, out.String(), "on serial-1\n")
	assert.Equal(t, []string{"iphone"}, d.profiles)
}

func TestTheCodesOfTheErrorsOfTheDevices(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]int{
		fmt.Errorf("%w: pixel", device.ErrUnknownProfile):                  http.StatusBadRequest,
		fmt.Errorf("%w: iphone", device.ErrNotLeased):                      http.StatusConflict,
		fmt.Errorf("%w: test runs on no device", device.ErrInvalidRequest): http.StatusBadRequest,
		fmt.Errorf("%w: app-ios", run.ErrBuildFailed):                      http.StatusUnprocessableEntity,
		fmt.Errorf("%w: released", device.ErrReleased):                     http.StatusUnprocessableEntity,
	} {
		assert.Equal(t, want, api.Status(err), err)
	}
}
