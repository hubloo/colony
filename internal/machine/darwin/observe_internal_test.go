package darwin

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/machine"
)

const gb = colonyfile.Memory(1 << 30)

type programs struct {
	outputs map[string]string
	failing map[string]bool
}

func (p programs) run(_ context.Context, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	if p.failing[line] {
		return "", errors.New("failed")
	}
	out, ok := p.outputs[line]
	if !ok {
		return "", errors.New("not found")
	}
	return out, nil
}

func newProbe(p programs) probe {
	return probe{
		run: p.run,
		tools: fstest.MapFS{
			"android-sdk/system-images/android-36/google_apis/arm64-v8a/system.img":  {},
			"android-sdk/system-images/android-35/default/arm64-v8a/system.img":      {},
			"android-sdk/system-images/android-36/google_apis/arm64-v8a/package.xml": {},
			"android-sdk/platform-tools/package.xml":                                 {},
			"android-sdk/platforms/android-36/package.xml":                           {},
			"bin/maestro":                                 {},
			"bin/ast-grep":                                {},
			"mise/installs/node/24.11.0/bin/node":         {},
			"mise/installs/node/20.19.5/bin/node":         {},
			"mise/installs/node/24":                       {Mode: fs.ModeSymlink},
			"mise/installs/pnpm/10.33.0/pnpm":             {},
			"mise/installs/pnpm/.lock":                    {},
			"mise/installs/java/21.0.2+13.0.LTS/bin/java": {},
			"mise/installs/README":                        {},
		},
		apps: fstest.MapFS{
			"Xcode.app/Contents/version.plist":      {},
			"Xcode-26.5.app/Contents/version.plist": {},
			"Xcode-beta.app/Contents/version.plist": {},
			"Safari.app/Contents/version.plist":     {},
		},
		disk: func(string) (machine.Disk, error) {
			return machine.Disk{Total: 512 * gb, Free: 300 * gb, Filesystem: "apfs"}, nil
		},
		root: "/Users/you/.colony",
		now:  func() time.Time { return time.Date(2026, 10, 30, 17, 0, 0, 0, time.FixedZone("CET", 3600)) },
	}
}

func fullPrograms() programs {
	return programs{failing: map[string]bool{}, outputs: map[string]string{
		"sysctl -n hw.ncpu":            "10\n",
		"sysctl -n hw.memsize":         "34359738368\n",
		"orbctl version":               "Version: 2.0.4 (2000400)\nCommit: abc\n",
		"orbctl config get memory_mib": "6144\n",
		"plutil -extract CFBundleShortVersionString raw /Applications/Xcode.app/Contents/version.plist":      "26.6\n",
		"plutil -extract CFBundleShortVersionString raw /Applications/Xcode-26.5.app/Contents/version.plist": "26.5\n",
		"xcrun simctl list runtimes --json": `{"runtimes":[{"name":"iOS 26.1","isAvailable":true},{"name":"iOS 18.6","isAvailable":false},{"name":"watchOS 26.0","isAvailable":true}]}`,
	}}
}

func TestObserve(t *testing.T) {
	t.Parallel()
	m := &mac{probe: newProbe(fullPrograms())}

	o, err := m.Observe(t.Context())

	require.NoError(t, err)
	assert.Equal(t, machine.Observed{
		At:             time.Date(2026, 10, 30, 16, 0, 0, 0, time.UTC),
		CPU:            10,
		Memory:         32 * gb,
		Disk:           machine.Disk{Total: 512 * gb, Free: 300 * gb, Filesystem: "apfs"},
		OrbStack:       "2.0.4",
		OrbStackMemory: 6 * gb,
		Toolchains: map[string][]string{
			"java":  {"21.0.2"},
			"node":  {"20.19.5", "24.11.0"},
			"pnpm":  {"10.33.0"},
			"xcode": {"26.5", "26.6"},
		},
		Xcodes:      map[string]string{"26.5": "/Applications/Xcode-26.5.app", "26.6": "/Applications/Xcode.app"},
		IOSRuntimes: []string{"iOS 26.1"},
		AndroidImages: []string{
			"system-images;android-35;default;arm64-v8a",
			"system-images;android-36;google_apis;arm64-v8a",
		},
		AndroidPackages: []string{"platform-tools", "platforms;android-36"},
		Tools:           []string{"ast-grep", "maestro"},
	}, o)
}

func TestObserveLeavesOutWhatItCannotMeasure(t *testing.T) {
	t.Parallel()
	p := newProbe(programs{outputs: map[string]string{
		"sysctl -n hw.ncpu":                 "8",
		"sysctl -n hw.memsize":              "17179869184",
		"xcrun simctl list runtimes --json": "not json",
	}})
	p.tools = fstest.MapFS{}
	p.apps = fstest.MapFS{"Xcode.app/Contents/version.plist": {}}
	m := &mac{probe: p}

	o, err := m.Observe(t.Context())

	require.NoError(t, err)
	assert.Empty(t, o.OrbStack)
	assert.Empty(t, o.Toolchains)
	assert.Empty(t, o.Xcodes)
	assert.Empty(t, o.IOSRuntimes)
	assert.Empty(t, o.AndroidImages)
	assert.Empty(t, o.AndroidPackages)
	assert.Empty(t, o.Tools)

	m.probe.apps = failingFS{}
	_, err = m.Observe(t.Context())
	require.NoError(t, err)
}

func TestTheVersionsOfAToolThatCannotBeReadAreLeftOut(t *testing.T) {
	t.Parallel()
	tools := fstest.MapFS{"mise/installs/node/24.11.0/bin/node": {}}

	assert.Empty(t, miseInstalls(failingDir{tools, "mise/installs/node"}))
}

type failingFS struct{}

func (failingFS) Open(string) (fs.File, error) { return nil, errors.New("closed") }

// failingDir is fsys where one folder cannot be read.
type failingDir struct {
	fs.FS
	broken string
}

func (f failingDir) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.broken {
		return nil, errors.New("closed")
	}
	return fs.ReadDir(f.FS, name)
}

func TestObserveFailsWithoutCoresMemoryOrDisk(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(p *programs, mp *probe){
		"cores":       func(p *programs, _ *probe) { p.failing["sysctl -n hw.ncpu"] = true },
		"cores text":  func(p *programs, _ *probe) { p.outputs["sysctl -n hw.ncpu"] = "ten" },
		"memory":      func(p *programs, _ *probe) { p.failing["sysctl -n hw.memsize"] = true },
		"memory text": func(p *programs, _ *probe) { p.outputs["sysctl -n hw.memsize"] = "lots" },
		"disk": func(_ *programs, mp *probe) {
			mp.disk = func(string) (machine.Disk, error) { return machine.Disk{}, errors.New("gone") }
		},
	} {
		p := fullPrograms()
		mp := newProbe(p)
		change(&p, &mp)
		mp.run = p.run
		_, err := (&mac{probe: mp}).Observe(t.Context())
		require.Error(t, err, name)
	}
}

func TestTheDiskOfARootNotMadeYetIsTheOneOfItsNearestFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var asked string
	m := &mac{probe: probe{disk: func(path string) (machine.Disk, error) {
		asked = path
		return machine.Disk{}, nil
	}}}

	_, err := m.Disk(filepath.Join(dir, "not", "yet"))

	require.NoError(t, err)
	assert.Equal(t, dir, asked)
	assert.Equal(t, "/", existing("/"))
}

func TestTheRealProgramsAndDisk(t *testing.T) {
	t.Parallel()
	out, err := runProgram(t.Context(), "sysctl", "-n", "hw.ncpu")
	require.NoError(t, err)
	assert.NotEmpty(t, strings.TrimSpace(out))

	_, err = runProgram(t.Context(), "false")
	require.Error(t, err)

	disk, err := diskOf(t.TempDir())
	require.NoError(t, err)
	assert.Positive(t, int64(disk.Total))
	assert.NotEmpty(t, disk.Filesystem)

	_, err = diskOf(filepath.Join(t.TempDir(), "none"))
	require.Error(t, err)

	assert.Equal(t, "apfs", filesystem([]int8{'a', 'p', 'f', 's', 0, 'x'}))
	assert.NotEmpty(t, OrbStackProgram("sh"))
	_, err = os.Stat(OrbStackProgram("sh"))
	require.NoError(t, err)
}
