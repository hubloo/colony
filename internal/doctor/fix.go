package doctor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/tool"
)

// Fixer installs what a Mac wants and lacks, as far as Colony can.
type Fixer struct {
	Tools      tool.Tools
	Toolchains tool.Toolchains
	// UserHas says whether the user already has a version of a toolchain, as their commands run
	// it: Colony uses it rather than install it again. Nil, the user has none.
	UserHas    machine.UserHas
	AndroidSDK AndroidSDK
}

// Fix installs what machine.yaml wants and the Mac lacks: the tools of the catalog it wants, or
// that what it wants needs (mise for the toolchains the user lacks, simslim and AXe for the iOS
// runtimes, sccache for rust, the command-line tools of Android for its SDK), each at its pin, and
// brings every tool the root has to its pin; the toolchains neither the user nor the root has;
// the packages of the Android SDK. It tells progress each step, and returns what is left to the
// hand of the user (Xcode, the iOS runtimes) with every failure joined.
func (f Fixer) Fix(ctx context.Context, w machine.Wanted, o machine.Observed, progress func(string)) (byHand []string, err error) {
	var errs []error
	missing := f.missingToolchains(ctx, w)
	// The tools the root has, mise among them, follow their pins even when nothing wants them now.
	installed, err := f.Tools.Installed()
	if err != nil {
		errs = append(errs, err)
	}
	tools := slices.Concat(w.Install.Tools, installed)
	if len(missing) > 0 {
		tools = append(tools, "mise")
	}
	if len(w.Install.IOSRuntimes) > 0 {
		tools = append(tools, "simslim", "axe")
	}
	if len(w.Install.Toolchains["rust"]) > 0 {
		// The compilations of rust are shared through it.
		tools = append(tools, "sccache")
	}
	android := w.AndroidPackages()
	if len(android) > 0 {
		// sdkmanager installs the rest of the Android SDK.
		tools = append(tools, "android-cmdline-tools")
	}
	slices.Sort(tools)
	for _, name := range slices.Compact(tools) {
		if err := f.tool(ctx, name, progress); err != nil {
			errs = append(errs, err)
		}
	}
	for _, xcode := range w.Install.Toolchains["xcode"] {
		if _, ok := o.Xcodes[xcode]; !ok {
			byHand = append(byHand, "Xcode "+xcode+": install it in /Applications (Xcode-"+xcode+".app), then colony doctor")
		}
	}
	for _, m := range missing {
		progress("installing " + m.name + " " + m.version)
		if err := f.Toolchains.Install(ctx, m.name, m.version); err != nil {
			errs = append(errs, err)
		}
	}
	for _, runtime := range w.Install.IOSRuntimes {
		if !slices.Contains(o.IOSRuntimes, runtime) {
			byHand = append(byHand, "the runtime "+runtime+": Xcode → Settings → Components, or xcodebuild -downloadPlatform iOS")
		}
	}
	if len(android) > 0 {
		if err := f.android(ctx, w, slices.Concat(android, w.Install.AndroidImages), progress); err != nil {
			errs = append(errs, err)
		}
	}
	return byHand, errors.Join(errs...)
}

// NewFix is the Fix of colony doctor --fix: a Fixer of the tools, the toolchains and the Android
// SDK the constructors give for the root of the Mac. It holds the tools of the root while it
// installs, so that two at once wait for each other rather than install the same tool together.
func NewFix(
	newTools func(machine.Paths) tool.Tools,
	newToolchains func(machine.Paths) tool.Toolchains,
	newAndroidSDK func(machine.Paths) AndroidSDK,
) machine.Fix {
	return func(ctx context.Context, paths machine.Paths, w machine.Wanted, o machine.Observed, has machine.UserHas, progress func(string)) ([]string, error) {
		release, err := hold(ctx, paths.Tools(), progress)
		if err != nil {
			return nil, err
		}
		defer release()
		f := Fixer{Tools: newTools(paths), Toolchains: newToolchains(paths), UserHas: has, AndroidSDK: newAndroidSDK(paths)}
		return f.Fix(ctx, w, o, progress)
	}
}

// NewBehind says which tools of the root are behind their pins, through the Tools newTools gives
// for the root of the Mac: colony doctor --fix upgrades them.
func NewBehind(newTools func(machine.Paths) tool.Tools) func(machine.Paths) ([]string, error) {
	return func(paths machine.Paths) ([]string, error) {
		tools := newTools(paths)
		installed, err := tools.Installed()
		if err != nil {
			return nil, err //nolint:wrapcheck // says the tools
		}
		var behind []string
		for _, name := range installed {
			state, err := tools.State(name)
			if err != nil {
				return nil, err //nolint:wrapcheck // names the tool
			}
			if state == tool.Outdated {
				behind = append(behind, name)
			}
		}
		return behind, nil
	}
}

type version struct{ name, version string }

// missingToolchains are the versions the Mac wants that neither the root nor the user has, Xcode
// apart, by toolchain then in the order machine.yaml gives them.
func (f Fixer) missingToolchains(ctx context.Context, w machine.Wanted) []version {
	var missing []version
	for _, name := range slices.Sorted(maps.Keys(w.Install.Toolchains)) {
		if name == "xcode" {
			continue
		}
		for _, v := range w.Install.Toolchains[name] {
			if !f.has(ctx, name, v) {
				missing = append(missing, version{name, v})
			}
		}
	}
	return missing
}

// has says whether a version of a toolchain is installed whole under the root, or is the one the
// user has.
func (f Fixer) has(ctx context.Context, name, v string) bool {
	if _, ok := f.Toolchains.Find(name, v); ok {
		return true
	}
	return f.UserHas != nil && f.UserHas(ctx, name, v)
}

// tool installs a tool at its pin unless it is current: absent, linked to another version or to
// nothing.
func (f Fixer) tool(ctx context.Context, name string, progress func(string)) error {
	state, err := f.Tools.State(name)
	if err != nil {
		return err //nolint:wrapcheck // names the tool
	}
	switch state {
	case tool.Current:
		return nil
	case tool.Outdated:
		progress("upgrading " + name)
	case tool.Broken:
		progress("repairing " + name)
	case tool.Absent:
		progress("installing " + name)
	}
	return f.Tools.Install(ctx, name) //nolint:wrapcheck // names the tool
}

// android installs the packages of the Android SDK the Mac lacks, on the first java it wants:
// the one of the root, or the user's own on the PATH.
func (f Fixer) android(ctx context.Context, w machine.Wanted, packages []string, progress func(string)) error {
	installed, err := f.AndroidSDK.Installed()
	if err != nil {
		return err //nolint:wrapcheck // says the SDK
	}
	var lacks []string
	for _, p := range packages {
		if !slices.Contains(installed, p) {
			lacks = append(lacks, p)
		}
	}
	if len(lacks) == 0 {
		return nil
	}
	java := w.Install.Toolchains["java"]
	if len(java) == 0 {
		return fmt.Errorf("%w: the Android SDK runs on java: add a version to install.toolchains.java of machine.yaml", ErrNoJava)
	}
	home, ok := f.Toolchains.Find("java", java[0])
	if !ok && !f.has(ctx, "java", java[0]) {
		return fmt.Errorf("%w: java %s, which the Android SDK runs on, is not installed", ErrNoJava, java[0])
	}
	progress("installing the Android SDK, its licenses accepted on your behalf: " + strings.Join(lacks, ", "))
	return f.AndroidSDK.Install(ctx, home, lacks) //nolint:wrapcheck // says the SDK
}
