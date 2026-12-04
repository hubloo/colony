package machine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/queue"
)

// ErrInvalidMachine is returned when machine.yaml cannot be read.
var ErrInvalidMachine = errors.New("INVALID_MACHINE_YAML")

// Machine measures the Mac: its cores, its memory, its disk, OrbStack, and the toolchains, Xcode,
// runtimes and tools it has.
type Machine interface {
	// Observe measures what the Mac has now. What cannot be measured is left out, never guessed:
	// a repository needing it is then told the Mac lacks it.
	Observe(ctx context.Context) (Observed, error)
	// XcodeApps reads the app of each version of Xcode the Mac has now (26.6:
	// /Applications/Xcode-26.6.app), for a run asking a version installed since the last measure.
	XcodeApps(ctx context.Context) map[string]string
	// Disk is the size and the free space of the volume holding path, or the nearest folder
	// holding it that exists.
	Disk(path string) (Disk, error)
}

// Wanted is machine.yaml: what the user wants of this Mac.
type Wanted struct {
	Install Install `yaml:"install"`
	Reserve Reserve `yaml:"reserve"`
	Devices Devices `yaml:"devices"`
}

// Install lists what colony doctor --fix installs.
type Install struct {
	Toolchains    map[string][]string `yaml:"toolchains"`
	IOSRuntimes   []string            `yaml:"ios_runtimes"`
	AndroidImages []string            `yaml:"android_images"`
	// AndroidPackages are the other packages of the Android SDK the builds need, as sdkmanager
	// names them (platforms;android-36, build-tools;36.0.0, ndk;27.1.12297006, cmake;3.22.1);
	// platform-tools and the emulator come with any of them or any image.
	AndroidPackages []string `yaml:"android_packages"`
	Tools           []string `yaml:"tools"`
}

// Reserve is what the runs never get: macOS and the apps of the user keep it.
type Reserve struct {
	CPU    float64           `yaml:"cpu"`
	Memory colonyfile.Memory `yaml:"memory"`
}

// Devices bounds the simulators and emulators of the Mac.
type Devices struct {
	MaxBooted int `yaml:"max_booted"`
	// Pools are the number of devices kept for each profile of device, by its name.
	Pools map[string]int `yaml:"pools"`
}

// Observed is machine.state.yaml: what Colony measured on this Mac.
type Observed struct {
	At       time.Time         `json:"at" yaml:"at"`
	CPU      int               `json:"cpu" yaml:"cpu"`
	Memory   colonyfile.Memory `json:"memory" yaml:"memory"`
	Disk     Disk              `json:"disk" yaml:"disk"`
	OrbStack string            `json:"orbstack" yaml:"orbstack"`
	// OrbStackMemory is the memory OrbStack may take, out of the budget of the runs.
	OrbStackMemory colonyfile.Memory `json:"orbstack_memory" yaml:"orbstack_memory"`
	// ServicesMemory is the memory the services of the root declare, all workspaces together,
	// when it was counted (ServicesCounted): OrbStack takes from the Mac what its containers
	// use, not all it may.
	ServicesMemory  colonyfile.Memory   `json:"services_memory" yaml:"services_memory"`
	ServicesCounted bool                `json:"services_counted" yaml:"services_counted"`
	Toolchains      map[string][]string `json:"toolchains" yaml:"toolchains"`
	// Xcodes are the apps of the versions of Xcode (26.6: /Applications/Xcode-26.6.app).
	Xcodes        map[string]string `json:"xcodes,omitempty" yaml:"xcodes,omitempty"`
	IOSRuntimes   []string          `json:"ios_runtimes" yaml:"ios_runtimes"`
	AndroidImages []string          `json:"android_images" yaml:"android_images"`
	// AndroidPackages are the packages of the Android SDK of the root but its images.
	AndroidPackages []string `json:"android_packages,omitempty" yaml:"android_packages,omitempty"`
	Tools           []string `json:"tools" yaml:"tools"`
}

// poolPattern is the name of a profile of device, as colony.yaml writes it.
var poolPattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// LoadWanted reads machine.yaml strictly; what it leaves out, each half of the reserve on its own,
// is what Defaults gives.
func LoadWanted(path string, observed Observed) (Wanted, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the file of the folder of Colony
	if errors.Is(err, os.ErrNotExist) {
		return Defaults(observed), nil
	}
	if err != nil {
		return Wanted{}, fmt.Errorf("read %s: %w", path, err)
	}
	var file wantedFile
	if err := yaml.UnmarshalWithOptions(data, &file, yaml.DisallowUnknownField()); err != nil {
		return Wanted{}, fmt.Errorf("%w: %s", ErrInvalidMachine, yaml.FormatError(err, false, true))
	}
	defaults := Defaults(observed)
	w := Wanted{Install: file.Install, Reserve: defaults.Reserve, Devices: file.Devices}
	if file.Reserve.CPU != nil {
		w.Reserve.CPU = *file.Reserve.CPU
	}
	if file.Reserve.Memory != nil {
		w.Reserve.Memory = *file.Reserve.Memory
	}
	if err := w.check(); err != nil {
		return Wanted{}, fmt.Errorf("%w: %s: %w", ErrInvalidMachine, path, err)
	}
	if w.Devices.MaxBooted == 0 {
		w.Devices.MaxBooted = defaults.Devices.MaxBooted
	}
	return w, nil
}

// wantedFile is machine.yaml as written: a half of the reserve it leaves out is told from one it
// sets to zero.
type wantedFile struct {
	Install Install `yaml:"install"`
	Reserve struct {
		CPU    *float64           `yaml:"cpu"`
		Memory *colonyfile.Memory `yaml:"memory"`
	} `yaml:"reserve"`
	Devices Devices `yaml:"devices"`
}

// check refuses what no Mac can mean: a negative reserve or bound, a pool not named as a profile
// of device is, or holding no device.
func (w Wanted) check() error {
	switch {
	case w.Reserve.CPU < 0 || w.Reserve.Memory < 0:
		return errors.New("reserve: a reserve is never negative")
	case w.Devices.MaxBooted < 0:
		return errors.New("devices.max_booted: never negative")
	}
	for _, name := range slices.Sorted(maps.Keys(w.Devices.Pools)) {
		if !poolPattern.MatchString(name) {
			return fmt.Errorf("devices.pools.%s: name a profile of device, as %s", name, poolPattern)
		}
		if w.Devices.Pools[name] < 1 {
			return fmt.Errorf("devices.pools.%s: a pool holds a device at least", name)
		}
	}
	return nil
}

// Defaults is what a Mac wants when its user says nothing: 2 cores and 4 GB kept for macOS and the
// apps of the user, and as many booted devices as its memory holds.
func Defaults(observed Observed) Wanted {
	const gb = colonyfile.Memory(1 << 30)
	booted := 1
	switch {
	case observed.Memory >= 48*gb:
		booted = 4
	case observed.Memory >= 24*gb:
		booted = 2
	}
	return Wanted{Reserve: Reserve{CPU: 2, Memory: 4 * gb}, Devices: Devices{MaxBooted: booted}}
}

// SaveObserved writes machine.state.yaml whole, never half: through a temporary file of its own,
// so that two measures at once never write the same one.
func SaveObserved(path string, observed Observed) error {
	data, err := yaml.Marshal(observed)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("move %s: %w", path, err)
	}
	return nil
}

// LoadObserved reads machine.state.yaml.
func LoadObserved(path string) (Observed, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the file of the folder of Colony
	if err != nil {
		return Observed{}, fmt.Errorf("read %s: %w", path, err)
	}
	var o Observed
	if err := yaml.Unmarshal(data, &o); err != nil {
		return Observed{}, fmt.Errorf("decode %s: %w", path, err)
	}
	return o, nil
}

// Measure measures the Mac, keeps what it measured in machine.state.yaml when the folder of
// Colony exists, and reads what machine.yaml wants. An error reading machine.yaml wraps
// ErrInvalidMachine when the file is wrong.
func Measure(ctx context.Context, m Machine, paths Paths) (Observed, Wanted, error) {
	observed, err := m.Observe(ctx)
	if err != nil {
		return Observed{}, Wanted{}, fmt.Errorf("measure the Mac: %w", err)
	}
	if _, err := os.Stat(paths.Colony()); err == nil {
		if err := SaveObserved(paths.State(), observed); err != nil {
			return Observed{}, Wanted{}, err
		}
	}
	wanted, err := LoadWanted(paths.Wanted(), observed)
	if err != nil {
		return Observed{}, Wanted{}, err
	}
	return observed, wanted, nil
}

// LastMeasure is the Mac as Colony last measured it (machine.state.yaml), with what it wants; false
// when it never measured it, or machine.yaml cannot be read. The service starts from it at once:
// measuring the Mac again takes half a minute under load, while the clients wait.
func LastMeasure(paths Paths) (Observed, Wanted, bool) {
	observed, err := LoadObserved(paths.State())
	if err != nil || observed.CPU == 0 {
		return Observed{}, Wanted{}, false
	}
	wanted, err := LoadWanted(paths.Wanted(), observed)
	if err != nil {
		return Observed{}, Wanted{}, false
	}
	return observed, wanted, true
}

// Budget is what the runs of the Mac may use together: what it has, less the reserve and the
// memory given to OrbStack.
func Budget(w Wanted, o Observed) queue.Budget {
	return queue.Budget{
		CPU:    max(float64(o.CPU)-w.Reserve.CPU, 0),
		Memory: max(o.Memory-w.Reserve.Memory-o.OrbStackTakes(), 0),
	}
}

// OrbStackOverhead is what OrbStack takes besides its containers: its machine, its engine.
const OrbStackOverhead colonyfile.Memory = 1 << 30

// OrbStackTakes is the memory OrbStack takes from the runs: what the services of the root
// declare and its own, once counted, never more than it may take.
func (o Observed) OrbStackTakes() colonyfile.Memory {
	if !o.ServicesCounted || o.OrbStack == "" {
		return o.OrbStackMemory
	}
	if o.OrbStackMemory == 0 {
		return o.ServicesMemory + OrbStackOverhead
	}
	return min(o.OrbStackMemory, o.ServicesMemory+OrbStackOverhead)
}

// Missing lists what machine.yaml wants installed that the Mac does not have.
func Missing(w Wanted, o Observed) []string {
	var missing []string
	for _, name := range slices.Sorted(maps.Keys(w.Install.Toolchains)) {
		for _, version := range w.Install.Toolchains[name] {
			if !slices.Contains(o.Toolchains[name], version) {
				missing = append(missing, name+" "+version)
			}
		}
	}
	for _, runtime := range w.Install.IOSRuntimes {
		if !slices.Contains(o.IOSRuntimes, runtime) {
			missing = append(missing, "runtime "+runtime)
		}
	}
	for _, image := range w.Install.AndroidImages {
		if !slices.Contains(o.AndroidImages, image) {
			missing = append(missing, "image "+image)
		}
	}
	for _, pkg := range w.AndroidPackages() {
		if !slices.Contains(o.AndroidPackages, pkg) {
			missing = append(missing, "android "+pkg)
		}
	}
	if len(w.Install.Toolchains["rust"]) > 0 && !slices.Contains(o.Tools, "sccache") {
		missing = append(missing, "sccache, for rust")
	}
	for _, tool := range w.Install.Tools {
		if !slices.Contains(o.Tools, tool) {
			missing = append(missing, tool)
		}
	}
	return missing
}

// Can lists what the work of a repository needs that the Mac lacks; empty, it can run it.
func Can(f *colonyfile.File, o Observed, budget queue.Budget) []string {
	var lacks []string
	for _, name := range slices.Sorted(maps.Keys(f.Toolchain)) {
		version := f.Toolchain[name]
		if !slices.Contains(o.Toolchains[name], version) {
			lacks = append(lacks, name+" "+version)
		}
	}
	if len(f.Services) > 0 && o.OrbStack == "" {
		lacks = append(lacks, "OrbStack, for the services")
	}
	for _, name := range slices.Sorted(maps.Keys(f.Devices)) {
		d := f.Devices[name]
		switch {
		case d.Platform == "ios" && !slices.Contains(o.IOSRuntimes, d.Runtime):
			lacks = append(lacks, fmt.Sprintf("runtime %s, for the profile %s", d.Runtime, name))
		case d.Platform == "android" && !slices.Contains(o.AndroidImages, d.Image):
			lacks = append(lacks, fmt.Sprintf("image %s, for the profile %s", d.Image, name))
		}
	}
	if len(f.Devices) > 0 && !slices.Contains(o.Tools, "maestro") {
		lacks = append(lacks, "maestro, for the devices")
	}
	for _, d := range f.Devices {
		if d.Platform == "ios" && !slices.Contains(o.Tools, "axe") {
			lacks = append(lacks, "axe, to drive the screens of the simulators")
			break
		}
	}
	for _, r := range runs(f) {
		if r.cpu > budget.CPU || r.memory > budget.Memory {
			lacks = append(lacks, fmt.Sprintf("room for %s (%.1f cores, %s; the Mac gives %.1f, %s)",
				r.name, r.cpu, r.memory, budget.CPU, budget.Memory))
		}
	}
	return lacks
}

type declared struct {
	name   string
	cpu    float64
	memory colonyfile.Memory
}

// runs lists every run of a file with what it declares, in a stable order.
func runs(f *colonyfile.File) []declared {
	var all []declared
	for _, name := range slices.Sorted(maps.Keys(f.Commands)) {
		c := f.Commands[name]
		all = append(all, declared{name, c.CPU, c.Memory})
	}
	for _, name := range slices.Sorted(maps.Keys(f.Extra)) {
		c := f.Extra[name]
		all = append(all, declared{name, c.CPU, c.Memory})
	}
	for _, name := range slices.Sorted(maps.Keys(f.Builds)) {
		b := f.Builds[name]
		all = append(all, declared{name, b.CPU, b.Memory})
	}
	for _, name := range slices.Sorted(maps.Keys(f.Processes)) {
		p := f.Processes[name]
		all = append(all, declared{name, p.CPU, p.Memory})
	}
	if a := f.App; a != nil {
		if a.IOS != nil {
			all = append(all, declared{"app ios", a.IOS.CPU, a.IOS.Memory})
		}
		if a.Android != nil {
			all = append(all, declared{"app android", a.Android.CPU, a.Android.Memory})
		}
	}
	return all
}

// AndroidBase are the packages of the Android SDK every Mac with Android has: adb, the emulator,
// and its command-line tools inside it (avdmanager finds the SDK from where it is).
var AndroidBase = []string{"cmdline-tools;latest", "emulator", "platform-tools"}

// AndroidPackages are the packages of the Android SDK machine.yaml wants but its images: those it
// names, and AndroidBase with any of them or any image. None without Android.
func (w Wanted) AndroidPackages() []string {
	if len(w.Install.AndroidImages) == 0 && len(w.Install.AndroidPackages) == 0 {
		return nil
	}
	pkgs := append(slices.Clone(AndroidBase), w.Install.AndroidPackages...)
	slices.Sort(pkgs)
	return slices.Compact(pkgs)
}
