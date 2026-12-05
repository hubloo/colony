package jobs_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/run"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// deviceFile has an app built by a line, and a command run on its devices.
const deviceFile = `version: 1
ports: [metro, http]
metro: { framework: expo, cpu: 1, memory: 1g }
install:
  run: "echo $COLONY_ENV >> ../installs"
  when: [lock.txt]
app:
  id: { ios: com.example.app, android: com.example.app }
  scheme: example
  ios: { build: "mkdir -p build/App.app && echo $COLONY_ENV > build/App.app/App", key: echo k1, output: build/App.app, cpu: 1, memory: 1g }
  android: { build: "echo broken; exit 3", key: echo k1, output: build/app.apk, cpu: 1, memory: 1g }
devices:
  iphone: { platform: ios, model: iPhone 17, runtime: iOS 26.1, default: true }
  pixel: { platform: android, image: 'system-images;android-36;google_apis;arm64-v8a' }
commands:
  test: { run: "echo testing", cpu: 1, memory: 1g }
  test:e2e: { run: 'echo "on $COLONY_DEVICE as $COLONY_DEVICE_PROFILE ($COLONY_DEVICE_PLATFORM): $@"; case "$1" in fail*) exit 1 ;; esac', devices: [iphone, pixel], args: required, cpu: 1, memory: 1g }
  check: [test]
`

// fakeDevices lends a device of each profile asked, noting what it is asked.
type fakeDevices struct {
	mu    sync.Mutex
	asked []string
	ended []bool
	envs  []device.Environment
	files []*colonyfile.File
	err   error
}

func (d *fakeDevices) note(e device.Environment, f *colonyfile.File, what string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, what)
	d.envs = append(d.envs, e)
	d.files = append(d.files, f)
}

func (d *fakeDevices) LeaseForRun(_ context.Context, e device.Environment, f *colonyfile.File, out io.Writer, profile string) ([]string, func(bool, io.Writer), error) {
	d.note(e, f, "lease "+profile)
	if d.err != nil {
		return nil, nil, d.err
	}
	_, _ = io.WriteString(out, "[colony: "+profile+" leased]\n")
	return []string{"COLONY_DEVICE=serial-" + profile, "COLONY_DEVICE_PROFILE=" + profile, "COLONY_DEVICE_PLATFORM=" + f.Devices[profile].Platform},
		func(failed bool, _ io.Writer) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.ended = append(d.ended, failed)
		}, nil
}

func (d *fakeDevices) Do(_ context.Context, e device.Environment, f *colonyfile.File, req device.Request, out io.Writer) (string, error) {
	d.note(e, f, req.Action+" "+req.Name)
	_, _ = io.WriteString(out, "progress\n")
	return "done\n", d.err
}

func (d *fakeDevices) Close(context.Context) error           { return nil }
func (d *fakeDevices) Release(context.Context, string) error { return nil }
func (d *fakeDevices) Reconcile(context.Context) error       { return nil }
func (d *fakeDevices) Watch(context.Context, time.Duration)  {}

func TestACommandNamingDevicesRunsOnOneOfThem(t *testing.T) {
	t.Parallel()
	s := newStack(t, deviceFile, map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")
	devices := &fakeDevices{}
	s.jobs.SetDevices(devices)

	f := s.runToEnd(t, dir, "test:e2e", ".maestro/login.yaml")
	require.NoError(t, f.end.Err)
	assert.Contains(t, f.out, "[colony: iphone leased]\non serial-iphone as iphone (ios): .maestro/login.yaml\n", "the first profile it names")

	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "test:e2e", Args: []string{"flow.yaml"}, On: "pixel", Passed: run.Passed{}})
	require.NoError(t, err)
	f = follow(t, job, time.Minute)
	assert.Contains(t, f.out, "on serial-pixel as pixel (android): flow.yaml\n", "the profile --on names")

	assert.Equal(t, []string{"lease iphone", "lease pixel"}, devices.asked)
	assert.Equal(t, []bool{false, false}, devices.ended)
	e := devices.envs[0]
	assert.Equal(t, "task_1", e.Name)
	assert.Equal(t, "acme/api", e.Repo)
	assert.Equal(t, dir, e.Worktree)
	assert.Equal(t, filepath.Join(s.paths.Root, "repos", "acme", "api", "git", "info", "exclude"), e.Exclude)
	assert.Contains(t, e.Ports, "metro")
	assert.Zero(t, e.Mocks, "no mock")
}

func TestARunOnADeviceThatFailsSaysSoToItsDevice(t *testing.T) {
	t.Parallel()
	s := newStack(t, deviceFile, map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")
	devices := &fakeDevices{}
	s.jobs.SetDevices(devices)

	f := s.runToEnd(t, dir, "test:e2e", "fail.yaml")

	require.NoError(t, f.end.Err)
	assert.Equal(t, 1, f.end.Results[len(f.end.Results)-1].ExitCode)
	assert.Equal(t, []bool{true}, devices.ended, "what the device showed is kept")
}

func TestARunOnADeviceIsRefusedClearly(t *testing.T) {
	t.Parallel()
	s := newStack(t, deviceFile, map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")

	f := s.runToEnd(t, dir, "test:e2e", "flow.yaml")
	require.ErrorIs(t, f.end.Err, device.ErrNoDevices, "a service lending no devices")

	devices := &fakeDevices{}
	s.jobs.SetDevices(devices)
	f = s.runToEnd(t, dir, "test:e2e")
	require.ErrorIs(t, f.end.Err, run.ErrArgsRequired, "refused before a device is leased")
	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "test", On: "pixel"})
	require.NoError(t, err)
	require.ErrorIs(t, follow(t, job, time.Minute).end.Err, device.ErrInvalidRequest, "test runs on no device")
	job, err = s.jobs.Run(jobs.Request{Folder: dir, Command: "test:e2e", Args: []string{"x"}, On: "ipad"})
	require.NoError(t, err)
	require.ErrorIs(t, follow(t, job, time.Minute).end.Err, device.ErrInvalidRequest, "a profile it does not name")
	assert.Empty(t, devices.asked)

	devices.err = errors.New("DEVICE_BROKEN")
	f = s.runToEnd(t, dir, "test:e2e", "flow.yaml")
	require.ErrorContains(t, f.end.Err, "test:e2e on iphone: DEVICE_BROKEN")
}

func TestTheAppOfAnEnvironmentIsBuiltAfterItsSetup(t *testing.T) {
	t.Parallel()
	s := newStack(t, deviceFile, map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")
	f, err := colonyfile.Load(filepath.Join(dir, colonyfile.FileName))
	require.NoError(t, err)
	apps := s.jobs.Apps()
	e := device.Environment{Name: "task_1", Worktree: dir}
	var out strings.Builder

	require.NoError(t, apps.Build(t.Context(), e, f, "app-ios", &out))
	built, err := os.ReadFile(filepath.Join(dir, "build", "App.app", "App"))
	require.NoError(t, err)
	assert.Equal(t, "task_1\n", string(built))
	assert.Equal(t, []string{"task_1"}, installs(t, dir), "installed first")

	err = apps.Build(t.Context(), e, f, "app-android", &out)
	require.ErrorIs(t, err, run.ErrBuildFailed)
	assert.Contains(t, err.Error(), "build:app-android exited 3")

	require.Error(t, apps.Build(t.Context(), device.Environment{Name: "gone"}, f, "app-ios", &out))
}

func TestAnAppReachesWhatItsEnvironmentRuns(t *testing.T) {
	t.Parallel()
	s := newStack(t, processFile, nil)
	dir := s.env(t, "task_1")
	assert.Nil(t, s.jobs.AppProcesses(), "a service running no processes")
	j, _ := withProcesses(t, s)
	f, err := colonyfile.Load(filepath.Join(dir, colonyfile.FileName))
	require.NoError(t, err)

	require.NoError(t, j.AppProcesses().StartForApp(t.Context(), device.Environment{Name: "task_1"}, f), "no metro, no dependency")
	require.ErrorIs(t, j.AppProcesses().StartForApp(t.Context(), device.Environment{Name: "gone"}, f), env.ErrEnvNotFound)
}

func TestColonyDeviceActsInTheEnvironmentOfItsFolder(t *testing.T) {
	t.Parallel()
	s := newStack(t, strings.Replace(deviceFile, "commands:", "services:\n  sms: { type: mock, routes: mocks/sms }\ncommands:", 1),
		map[string]string{"lock.txt": "1\n", "mocks/sms/routes.yaml": "[]\n"})
	dir := s.env(t, "task_1")
	ctx := t.Context()
	accepted := func(string) {}

	_, err := s.jobs.Device(ctx, device.Request{Dir: dir, Action: device.ActionLease}, accepted, io.Discard)
	require.ErrorIs(t, err, device.ErrNoDevices)

	devices := &fakeDevices{}
	s.jobs.SetDevices(devices)
	listener, err := mock.NewListener("127.0.0.1:19990", []byte("secret"), func(context.Context) ([]mock.Environment, error) { return nil, nil }, zerolog.Nop())
	require.NoError(t, err)
	s.jobs.SetMocks(listener)
	var told string
	var out strings.Builder
	answer, err := s.jobs.Device(ctx, device.Request{Dir: filepath.Join(dir, "src"), Action: device.ActionLease, Name: "pixel"}, func(e string) { told = e }, &out)
	require.NoError(t, err)
	assert.Equal(t, "done\n", answer)
	assert.Equal(t, "progress\n", out.String())
	assert.Equal(t, "task_1", told)
	assert.Equal(t, 19990, devices.envs[0].Mocks, "the port of the mocks of the Mac")
	assert.NotNil(t, devices.files[0])

	require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte("version: [\n"), 0o600))
	_, err = s.jobs.Device(ctx, device.Request{Dir: dir, Action: device.ActionTap, Args: []string{"OK"}}, accepted, io.Discard)
	require.ErrorIs(t, err, colonyfile.ErrInvalidFile)
	for _, action := range []string{device.ActionList, device.ActionRelease} {
		_, err = s.jobs.Device(ctx, device.Request{Dir: dir, Action: action}, accepted, io.Discard)
		require.NoError(t, err, "%s acts on what the environment holds", action)
	}
	assert.Nil(t, devices.files[len(devices.files)-1])

	_, err = s.jobs.Device(ctx, device.Request{Dir: t.TempDir(), Action: device.ActionList}, accepted, io.Discard)
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestTheRunCommandsNameTheDeviceOfARun(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var asked []string
	c := apitest.ServeHandler(t, versioned(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req colonyv1.RunCommandRequest
		_ = protojson.Unmarshal(body, &req)
		mu.Lock()
		asked = append(asked, req.GetCommand()+" on "+req.GetOn()+": "+strings.Join(req.GetArgs(), " "))
		mu.Unlock()
		line(w, ended())
	}))
	dir := t.TempDir()

	for _, args := range [][]string{
		{"test:e2e", "--on", "pixel", "--", "flow.yaml"},
		{"test:e2e", "--no-cache", "--on=iphone", "flow.yaml"},
		{"test:e2e", "flow.yaml", "--on", "x"},
		{"run", "e2e", "--on", "pixel", "--", "a"},
	} {
		_, err := colony(t, c, dir, nil, args...)
		require.NoError(t, err, args)
	}
	_, err := colony(t, c, dir, nil, "test:e2e", "--on")
	assert.Equal(t, cli.ExitRefused, cli.Code(err))
	require.ErrorIs(t, err, jobs.ErrInvalidFlag)

	assert.Equal(t, []string{
		"test:e2e on pixel: flow.yaml", "test:e2e on iphone: flow.yaml", "test:e2e on : flow.yaml --on x", "e2e on pixel: a",
	}, asked)
}
