// Package darwin measures a Mac with the programs of macOS (sysctl, statfs, plutil, simctl), orbctl
// of OrbStack, and the folders of the tools of the root.
package darwin

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/machine"
)

// programTimeout bounds each program a measure runs: one that hangs (simctl on a Mac under load)
// leaves its part of the measure out rather than the service waiting for ever.
const programTimeout = 2 * time.Minute

// waitDelay is how long a program killed, or done, may leave its output open to a child.
const waitDelay = 5 * time.Second

// probe is what a Mac is read through: the real one, or the fakes of the tests.
type probe struct {
	// run runs a program and returns what it printed.
	run func(ctx context.Context, name string, args ...string) (string, error)
	// tools is the folder of the tools of the root: the Android SDK, the mise and the tools Colony
	// installs.
	tools fs.FS
	// apps is /Applications, where the versions of Xcode are.
	apps fs.FS
	// disk measures the volume holding a path.
	disk func(path string) (machine.Disk, error)
	root string
	now  func() time.Time
}

type mac struct {
	probe probe
}

// New returns the Machine of this Mac, the tools and the disk of the root of paths with it.
func New(paths machine.Paths) machine.Machine {
	return &mac{probe: probe{
		run:   runProgram,
		tools: os.DirFS(paths.Tools()),
		apps:  os.DirFS("/Applications"),
		disk:  diskOf,
		root:  paths.Root,
		now:   time.Now,
	}}
}

// systemPrograms are the programs of macOS a measure runs, by their path: a service started with
// an environment of its own, its PATH empty or short, finds them all the same.
var systemPrograms = map[string]string{
	"sysctl": "/usr/sbin/sysctl",
	"plutil": "/usr/bin/plutil",
	"xcrun":  "/usr/bin/xcrun",
}

func runProgram(ctx context.Context, name string, args ...string) (string, error) {
	if name == "orbctl" {
		name = OrbStackProgram(name)
	}
	if path, ok := systemPrograms[name]; ok {
		name = path
	}
	ctx, cancel := context.WithTimeout(ctx, programTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the fixed programs a measure reads the Mac with
	// A child the program leaves holding its output never keeps the measure waiting past its kill.
	cmd.WaitDelay = waitDelay
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return string(out), nil
}

var versionPattern = regexp.MustCompile(`[0-9]+\.[0-9]+(\.[0-9]+)?`)

// Observe measures what the Mac has. Its cores, its memory and its disk are needed; the rest is
// left out when it cannot be measured.
func (m *mac) Observe(ctx context.Context) (machine.Observed, error) {
	p := m.probe
	o := machine.Observed{At: p.now().UTC(), Toolchains: map[string][]string{}}
	cpu, err := p.run(ctx, "sysctl", "-n", "hw.ncpu")
	if err != nil {
		return machine.Observed{}, fmt.Errorf("cores: %w", err)
	}
	if o.CPU, err = strconv.Atoi(strings.TrimSpace(cpu)); err != nil {
		return machine.Observed{}, fmt.Errorf("cores %q: %w", cpu, err)
	}
	memory, err := p.run(ctx, "sysctl", "-n", "hw.memsize")
	if err != nil {
		return machine.Observed{}, fmt.Errorf("memory: %w", err)
	}
	bytes, err := strconv.ParseInt(strings.TrimSpace(memory), 10, 64)
	if err != nil {
		return machine.Observed{}, fmt.Errorf("memory %q: %w", memory, err)
	}
	o.Memory = colonyfile.Memory(bytes)
	if o.Disk, err = m.Disk(p.root); err != nil {
		return machine.Observed{}, fmt.Errorf("disk: %w", err)
	}
	if out, err := p.run(ctx, "orbctl", "version"); err == nil {
		o.OrbStack = versionPattern.FindString(out)
	}
	if out, err := p.run(ctx, "orbctl", "config", "get", "memory_mib"); err == nil {
		if mib, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64); err == nil {
			o.OrbStackMemory = colonyfile.Memory(mib << 20)
		}
	}
	o.Toolchains = miseInstalls(p.tools)
	if xcodes := m.XcodeApps(ctx); len(xcodes) > 0 {
		o.Xcodes = xcodes
		o.Toolchains["xcode"] = slices.Sorted(maps.Keys(xcodes))
	}
	if out, err := p.run(ctx, "xcrun", "simctl", "list", "runtimes", "--json"); err == nil {
		o.IOSRuntimes = iosRuntimes(out)
	}
	o.AndroidImages = androidImages(p.tools)
	o.AndroidPackages = androidPackages(p.tools)
	o.Tools = installedTools(p.tools)
	return o, nil
}

// XcodeApps reads the version of each Xcode of /Applications (Xcode.app, Xcode-26.6.app): the app
// of each version, the first by name when two have the same.
func (m *mac) XcodeApps(ctx context.Context) map[string]string {
	entries, err := fs.ReadDir(m.probe.apps, ".")
	if err != nil {
		return nil
	}
	apps := map[string]string{}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "Xcode") || !strings.HasSuffix(e.Name(), ".app") {
			continue
		}
		plist := path.Join("/Applications", e.Name(), "Contents", "version.plist")
		out, err := m.probe.run(ctx, "plutil", "-extract", "CFBundleShortVersionString", "raw", plist)
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(out); v != "" && apps[v] == "" {
			apps[v] = path.Join("/Applications", e.Name())
		}
	}
	return apps
}

// Disk is the size, the free space and the kind of the volume holding path, or the nearest folder
// holding it that exists: the root before it is made.
func (m *mac) Disk(path string) (machine.Disk, error) {
	return m.probe.disk(existing(path))
}

// miseInstalls reads the toolchains the mise of the root installed (tools/mise/installs/<tool>/
// <version>), never those of the home: the versions mise links to others (24 to 24.11.0) left out.
func miseInstalls(tools fs.FS) map[string][]string {
	toolchains := map[string][]string{}
	names, err := fs.ReadDir(tools, "mise/installs")
	if err != nil {
		return toolchains
	}
	for _, name := range names {
		if !name.IsDir() {
			continue
		}
		versions, err := fs.ReadDir(tools, path.Join("mise/installs", name.Name()))
		if err != nil {
			continue
		}
		for _, v := range versions {
			// A version is a folder, or a link out of the folder of its tool (rust: to the bin
			// of the cargo of the root); a link to another version is an alias (1.27 to 1.27.1).
			// One whose install never finished is not installed.
			dir := path.Join("mise/installs", name.Name(), v.Name())
			if (v.IsDir() || absoluteLink(tools, dir)) && versionPattern.MatchString(v.Name()) && whole(tools, name.Name(), v.Name()) {
				// A version with its build (java 21.0.2+13.0.LTS) is its version.
				version, _, _ := strings.Cut(v.Name(), "+")
				toolchains[name.Name()] = append(toolchains[name.Name()], version)
			}
		}
		slices.Sort(toolchains[name.Name()])
		toolchains[name.Name()] = slices.Compact(toolchains[name.Name()])
	}
	return toolchains
}

// iosRuntimes reads `xcrun simctl list runtimes --json`: the available iOS runtimes.
func iosRuntimes(out string) []string {
	var list struct {
		Runtimes []struct {
			Name        string `json:"name"`
			IsAvailable bool   `json:"isAvailable"`
		} `json:"runtimes"`
	}
	if json.Unmarshal([]byte(out), &list) != nil {
		return nil
	}
	var runtimes []string
	for _, r := range list.Runtimes {
		if r.IsAvailable && strings.HasPrefix(r.Name, "iOS ") {
			runtimes = append(runtimes, r.Name)
		}
	}
	slices.Sort(runtimes)
	return runtimes
}

// androidImages reads the system images of the Android SDK of the root, as sdkmanager names
// them: system-images;android-36;google_apis;arm64-v8a.
func androidImages(tools fs.FS) []string {
	matches, err := fs.Glob(tools, "android-sdk/system-images/*/*/*/system.img")
	if err != nil {
		return nil
	}
	var images []string
	for _, m := range matches {
		parts := strings.Split(path.Dir(m), "/")
		images = append(images, "system-images;"+strings.Join(parts[2:], ";"))
	}
	slices.Sort(images)
	return images
}

// androidPackages reads the packages of the Android SDK of the root but its images, as
// sdkmanager names them: each folder holding a package.xml, one level down (platform-tools) or
// two (platforms;android-36, build-tools;36.0.0).
func androidPackages(tools fs.FS) []string {
	var pkgs []string
	for _, pattern := range []string{"android-sdk/*/package.xml", "android-sdk/*/*/package.xml"} {
		matches, err := fs.Glob(tools, pattern)
		if err != nil {
			continue
		}
		for _, m := range matches {
			parts := strings.Split(path.Dir(m), "/")[1:]
			if parts[0] == "system-images" {
				continue
			}
			pkgs = append(pkgs, strings.Join(parts, ";"))
		}
	}
	slices.Sort(pkgs)
	return pkgs
}

// whole says whether the install of a version of a toolchain by mise finished: its folder holds
// something, and mise has not marked it unfinished in its state.
func whole(tools fs.FS, name, version string) bool {
	entries, err := fs.ReadDir(tools, path.Join("mise/installs", name, version))
	if err != nil || len(entries) == 0 {
		return false
	}
	_, err = fs.Stat(tools, path.Join("mise/state/incomplete-installs", name, version, "incomplete"))
	return err != nil
}

// installedTools lists the tools Colony installs that tools/bin holds, each linked to a program
// that is there: a broken link is not installed, nor a link being swapped in.
func installedTools(tools fs.FS) []string {
	entries, err := fs.ReadDir(tools, "bin")
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".next") {
			continue
		}
		if _, err := fs.Stat(tools, path.Join("bin", e.Name())); err == nil {
			names = append(names, e.Name())
		}
	}
	return names
}

// absoluteLink says whether name is a link to an absolute path.
func absoluteLink(fsys fs.FS, name string) bool {
	target, err := fs.ReadLink(fsys, name)
	return err == nil && path.IsAbs(target)
}

// orbStackApp holds the programs of OrbStack, which it links into /usr/local/bin only when asked.
const orbStackApp = "/Applications/OrbStack.app/Contents/MacOS"

// OrbStackProgram is a program of OrbStack (orbctl, docker): the one on the PATH, or the one of
// its app when OrbStack was never asked to link them.
func OrbStackProgram(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	for _, dir := range []string{"bin", "xbin"} {
		path := filepath.Join(orbStackApp, dir, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return name
}

// existing is path, or the nearest folder holding it that exists.
func existing(path string) string {
	for {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return path
		}
		path = parent
	}
}

func diskOf(path string) (machine.Disk, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return machine.Disk{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	block := int64(st.Bsize)
	return machine.Disk{
		Total:      colonyfile.Memory(int64(st.Blocks) * block), //nolint:gosec // block counts of a disk fit an int64
		Free:       colonyfile.Memory(int64(st.Bavail) * block), //nolint:gosec // block counts of a disk fit an int64
		Filesystem: filesystem(st.Fstypename[:]),
	}, nil
}

// filesystem reads the name of the kind of a volume statfs gives, up to its first zero.
func filesystem(name []int8) string {
	b := make([]byte, 0, len(name))
	for _, c := range name {
		if c == 0 {
			break
		}
		b = append(b, byte(c)) //nolint:gosec // the bytes of a name, read back as they were written
	}
	return string(b)
}
