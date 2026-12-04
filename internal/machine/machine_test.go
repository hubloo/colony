package machine_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/mocks"
	"github.com/hubloo/colony/internal/queue"
)

const gb = colonyfile.Memory(1 << 30)

func observed() machine.Observed {
	return machine.Observed{
		CPU:           10,
		Memory:        32 * gb,
		OrbStack:      "2.0.4",
		Toolchains:    map[string][]string{"node": {"24.11.0"}, "pnpm": {"10.33.0"}, "xcode": {"26.6"}},
		IOSRuntimes:   []string{"iOS 26.1"},
		AndroidImages: []string{"system-images;android-36;google_apis;arm64-v8a"},
		Tools:         []string{"maestro", "axe"},
	}
}

func TestDefaultsFollowTheMemory(t *testing.T) {
	t.Parallel()
	for memory, booted := range map[colonyfile.Memory]int{16 * gb: 1, 32 * gb: 2, 64 * gb: 4} {
		w := machine.Defaults(machine.Observed{Memory: memory})
		assert.Equal(t, booted, w.Devices.MaxBooted, memory)
		assert.Equal(t, machine.Reserve{CPU: 2, Memory: 4 * gb}, w.Reserve)
	}
}

func TestLoadWanted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, machine.WantedFile)

	w, err := machine.LoadWanted(path, observed())
	require.NoError(t, err)
	assert.Equal(t, machine.Defaults(observed()), w)

	require.NoError(t, os.WriteFile(path, []byte(`install:
  toolchains: { node: [24.11.0, 20.19.5] }
  ios_runtimes: ["iOS 26.1", "iOS 18.6"]
devices:
  pools: { iphone: 2 }
`), 0o600))
	w, err = machine.LoadWanted(path, observed())
	require.NoError(t, err)
	assert.Equal(t, []string{"24.11.0", "20.19.5"}, w.Install.Toolchains["node"])
	assert.Equal(t, 2, w.Devices.Pools["iphone"])
	assert.Equal(t, 2, w.Devices.MaxBooted, "the default of its memory")
	assert.Equal(t, 4*gb, w.Reserve.Memory, "the default reserve")

	require.NoError(t, os.WriteFile(path, []byte("reserve: { cpu: 1, memory: 2g }\ndevices: { max_booted: 5 }\n"), 0o600))
	w, err = machine.LoadWanted(path, observed())
	require.NoError(t, err)
	assert.Equal(t, machine.Reserve{CPU: 1, Memory: 2 * gb}, w.Reserve)
	assert.Equal(t, 5, w.Devices.MaxBooted)

	require.NoError(t, os.WriteFile(path, []byte("reserve: { cpu: 6 }\n"), 0o600))
	w, err = machine.LoadWanted(path, observed())
	require.NoError(t, err)
	assert.Equal(t, machine.Reserve{CPU: 6, Memory: 4 * gb}, w.Reserve, "the default memory kept")

	require.NoError(t, os.WriteFile(path, []byte("reserve: { memory: 8g }\n"), 0o600))
	w, err = machine.LoadWanted(path, observed())
	require.NoError(t, err)
	assert.Equal(t, machine.Reserve{CPU: 2, Memory: 8 * gb}, w.Reserve, "the default cores kept")

	require.NoError(t, os.WriteFile(path, []byte("reserve: { cpu: 0, memory: 0g }\n"), 0o600))
	w, err = machine.LoadWanted(path, observed())
	require.NoError(t, err)
	assert.Equal(t, machine.Reserve{}, w.Reserve, "nothing kept, as written")

	_, err = machine.LoadWanted(dir, observed())
	require.Error(t, err, "a folder cannot be read as the file")
}

func TestLoadWantedRefusesWhatNoMacMeans(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"an unknown key":         "bogus: 1\n",
		"the git of a host":      "git: { committer: 'Bot <bot@example.com>' }\n",
		"a negative reserve":     "reserve: { cpu: -1 }\n",
		"a negative memory":      "reserve: { memory: -1g }\n",
		"a negative bound":       "devices: { max_booted: -1 }\n",
		"a pool not a profile":   "devices: { pools: { 'iPhone 17': 2 } }\n",
		"a pool holding nothing": "devices: { pools: { iphone: 0 } }\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), machine.WantedFile)
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

			_, err := machine.LoadWanted(path, observed())

			require.ErrorIs(t, err, machine.ErrInvalidMachine)
		})
	}
}

func TestObservedRoundTrip(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), machine.StateFile)
	o := observed()
	o.At = time.Date(2026, 10, 30, 16, 2, 11, 0, time.UTC)
	o.Disk = machine.Disk{Total: 512 * gb, Free: 318 * gb, Filesystem: "apfs"}
	require.NoError(t, machine.SaveObserved(path, o))
	got, err := machine.LoadObserved(path)
	require.NoError(t, err)
	assert.Equal(t, o, got)

	_, err = machine.LoadObserved(filepath.Join(t.TempDir(), "none"))
	require.Error(t, err)
	require.NoError(t, os.WriteFile(path, []byte("cpu: [\n"), 0o600))
	_, err = machine.LoadObserved(path)
	require.Error(t, err)
	require.Error(t, machine.SaveObserved(filepath.Join(t.TempDir(), "none", "x"), o))
	require.Error(t, machine.SaveObserved(t.TempDir(), o), "a folder in the way")
}

// TestTwoMeasuresAtOnceNeverWriteTheSameFile saves the measure from many goroutines: each writes
// a temporary file of its own, so every save succeeds and the file read is whole.
func TestTwoMeasuresAtOnceNeverWriteTheSameFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, machine.StateFile)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Go(func() {
			o := observed()
			o.CPU = i + 1
			errs <- machine.SaveObserved(path, o)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	got, err := machine.LoadObserved(path)
	require.NoError(t, err)
	assert.Positive(t, got.CPU)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file left")
}

func TestDiskIsAPFS(t *testing.T) {
	t.Parallel()
	assert.True(t, machine.Disk{Filesystem: "apfs"}.APFS())
	assert.False(t, machine.Disk{Filesystem: "hfs"}.APFS())
}

func TestBudget(t *testing.T) {
	t.Parallel()
	o := observed()
	o.OrbStackMemory = 6 * gb
	b := machine.Budget(machine.Defaults(o), o)
	assert.Equal(t, queue.Budget{CPU: 8, Memory: 22 * gb}, b)
	b = machine.Budget(machine.Defaults(o), machine.Observed{CPU: 1, Memory: gb, OrbStackMemory: 6 * gb})
	assert.Equal(t, queue.Budget{}, b)
}

func TestMissing(t *testing.T) {
	t.Parallel()
	w := machine.Wanted{Install: machine.Install{
		Toolchains:    map[string][]string{"node": {"24.11.0", "20.19.5"}, "go": {"1.27.1"}},
		IOSRuntimes:   []string{"iOS 26.1", "iOS 18.6"},
		AndroidImages: []string{"system-images;android-35;google_apis;arm64-v8a"},
		Tools:         []string{"maestro", "ast-grep"},
	}}
	assert.Equal(t, []string{
		"go 1.27.1", "node 20.19.5", "runtime iOS 18.6",
		"image system-images;android-35;google_apis;arm64-v8a", "android cmdline-tools;latest", "android emulator", "android platform-tools", "ast-grep",
	}, machine.Missing(w, observed()), "an image wants adb and the emulator too")
}

func TestAndroidPackagesComeWithTheBase(t *testing.T) {
	t.Parallel()
	assert.Nil(t, machine.Wanted{}.AndroidPackages(), "no Android, no package")
	w := machine.Wanted{Install: machine.Install{AndroidPackages: []string{"platforms;android-36", "emulator"}}}
	assert.Equal(t, []string{"cmdline-tools;latest", "emulator", "platform-tools", "platforms;android-36"}, w.AndroidPackages())
}

func TestRustWantsSccache(t *testing.T) {
	t.Parallel()
	w := machine.Wanted{}
	w.Install.Toolchains = map[string][]string{"rust": {"1.99.1"}}
	o := machine.Observed{Toolchains: map[string][]string{"rust": {"1.99.1"}}}
	assert.Equal(t, []string{"sccache, for rust"}, machine.Missing(w, o))
	o.Tools = []string{"sccache"}
	assert.Empty(t, machine.Missing(w, o))
}

func TestCan(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Load(filepath.Join("..", "colonyfile", "testdata", "mobile.yaml"))
	require.NoError(t, err)
	budget := queue.Budget{CPU: 8, Memory: 22 * gb}

	o := observed()
	o.Toolchains["java"] = []string{"17.0.13"}
	o.Toolchains["ruby"] = []string{"3.3.6"}
	assert.Empty(t, machine.Can(f, o, budget))

	bare := machine.Observed{Toolchains: map[string][]string{}}
	lacks := strings.Join(machine.Can(f, bare, queue.Budget{CPU: 4, Memory: 4 * gb}), "\n")
	for _, want := range []string{
		"node 24.11.0", "xcode 26.6",
		"runtime iOS 26.1, for the profile iphone",
		"image system-images;android-36;google_apis;arm64-v8a, for the profile pixel",
		"maestro, for the devices",
		"axe, to drive the screens of the simulators",
		"room for app ios (6.0 cores, 8g; the Mac gives 4.0, 4g)",
		"room for app android (6.0 cores, 8g; the Mac gives 4.0, 4g)",
	} {
		assert.Contains(t, lacks, want)
	}

	backend, err := colonyfile.Load(filepath.Join("..", "colonyfile", "testdata", "backend.yaml"))
	require.NoError(t, err)
	lacks = strings.Join(machine.Can(backend, bare, queue.Budget{CPU: 0.5, Memory: gb / 2}), "\n")
	for _, want := range []string{"OrbStack, for the services", "room for test ", "room for openapi", "room for server", "room for api "} {
		assert.Contains(t, lacks, want)
	}
}

func TestOrbStackTakesWhatTheServicesDeclare(t *testing.T) {
	t.Parallel()
	o := machine.Observed{Memory: 32 * gb, OrbStack: "2.2.3", OrbStackMemory: 16 * gb}
	w := machine.Wanted{}
	w.Reserve.Memory = 6 * gb
	assert.Equal(t, 10*gb, machine.Budget(w, o).Memory, "all it may take, uncounted")
	o.ServicesMemory, o.ServicesCounted = 4*gb, true
	assert.Equal(t, 21*gb, machine.Budget(w, o).Memory, "what its containers declare and its own")
	o.ServicesMemory = 30 * gb
	assert.Equal(t, 10*gb, machine.Budget(w, o).Memory, "never more than it may take")
	o.OrbStackMemory = 0
	o.ServicesMemory = 4 * gb
	assert.Equal(t, 21*gb, machine.Budget(w, o).Memory, "no bound read: what they declare and its own")
	o.OrbStack = ""
	assert.Equal(t, 26*gb, machine.Budget(w, o).Memory, "no OrbStack: nothing taken")
}

func newMac(t *testing.T, o machine.Observed, err error) *mocks.Machine {
	t.Helper()
	m := mocks.NewMachine(t)
	m.EXPECT().Observe(mock.Anything).Return(o, err).Once()
	return m
}

func TestMeasureKeepsTheMeasureOnceTheRootExists(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}

	o, w, err := machine.Measure(t.Context(), newMac(t, observed(), nil), paths)
	require.NoError(t, err)
	assert.Equal(t, observed(), o)
	assert.Equal(t, machine.Defaults(o), w)
	assert.NoFileExists(t, paths.State(), "no root made by a measure")
	_, _, ok := machine.LastMeasure(paths)
	assert.False(t, ok, "never measured")

	require.NoError(t, os.MkdirAll(paths.Colony(), 0o750))
	_, _, err = machine.Measure(t.Context(), newMac(t, observed(), nil), paths)
	require.NoError(t, err)
	last, wanted, ok := machine.LastMeasure(paths)
	require.True(t, ok)
	assert.Equal(t, observed(), last)
	assert.Equal(t, wanted, machine.Defaults(last))

	require.NoError(t, os.WriteFile(paths.Wanted(), []byte("bogus: 1\n"), 0o600))
	_, _, ok = machine.LastMeasure(paths)
	assert.False(t, ok, "machine.yaml cannot be read")
	_, _, err = machine.Measure(t.Context(), newMac(t, observed(), nil), paths)
	require.ErrorIs(t, err, machine.ErrInvalidMachine)
}

func TestMeasureFailsWhenTheMacCannotBeMeasuredOrKept(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	_, _, err := machine.Measure(t.Context(), newMac(t, machine.Observed{}, errors.New("no sysctl")), paths)
	require.ErrorContains(t, err, "no sysctl")

	require.NoError(t, os.MkdirAll(paths.State(), 0o750))
	_, _, err = machine.Measure(t.Context(), newMac(t, observed(), nil), paths)
	require.Error(t, err, "a folder in the way of machine.state.yaml")
}
