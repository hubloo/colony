package machine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/mocks"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// user has the versions given, by toolchain.
func user(has map[string]string) machine.UserHas {
	return func(_ context.Context, name, version string) bool { return has[name] == version }
}

func TestWithUserCountsTheToolchainsOfTheUser(t *testing.T) {
	t.Parallel()
	o := observed()
	versions := map[string][]string{"node": {"24.11.0", "20.19.5"}, "go": {"1.27.1"}, "xcode": {"26.5"}, "java": {"17.0.2"}}

	with := o.WithUser(t.Context(), versions, user(map[string]string{"node": "20.19.5", "go": "1.27.1", "xcode": "26.5"}))

	assert.Equal(t, map[string][]string{
		"node": {"20.19.5", "24.11.0"}, "go": {"1.27.1"}, "pnpm": {"10.33.0"}, "xcode": {"26.6"},
	}, with.Toolchains, "Xcode is measured as its apps, never asked")
	assert.Equal(t, observed().Toolchains, o.Toolchains, "the measure itself is left as it is")
	assert.Equal(t, o, o.WithUser(t.Context(), versions, nil), "nothing known of the user")
	assert.Equal(t, map[string][]string{"go": {"1.27.1"}},
		machine.Observed{}.WithUser(t.Context(), versions, user(map[string]string{"go": "1.27.1"})).Toolchains)
}

// remeasured is a Mac measured as before, then as after.
func remeasured(t *testing.T, before, after machine.Observed) *mocks.Machine {
	t.Helper()
	m := mocks.NewMachine(t)
	m.EXPECT().Observe(mock.Anything).Return(before, nil).Once()
	m.EXPECT().Observe(mock.Anything).Return(after, nil).Once()
	return m
}

func wants(t *testing.T, yaml string) machine.Paths {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Colony(), 0o750))
	require.NoError(t, os.WriteFile(paths.Wanted(), []byte(yaml), 0o600))
	return paths
}

func TestDoctorSaysWhatTheMacLacks(t *testing.T) {
	t.Parallel()
	paths := wants(t, "install:\n  toolchains: { node: [24.11.0, 20.19.5], go: [1.27.1] }\n  tools: [maestro, ast-grep]\n")

	out, err := doctor(t, paths, newMac(t, measured(), nil))

	require.ErrorIs(t, err, machine.ErrMachineIncomplete)
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
	assert.Contains(t, out, "missing: go 1.27.1, node 20.19.5, ast-grep\n")

	out, err = doctorWith(t, paths, newMac(t, measured(), nil), machine.Installs{UserHas: user(map[string]string{"node": "20.19.5", "go": "1.27.1"})})
	require.ErrorIs(t, err, machine.ErrMachineIncomplete)
	assert.Contains(t, out, "missing: ast-grep\n", "the toolchains the user has are not missing")
}

func TestDoctorHasNoFixWithoutInstalls(t *testing.T) {
	t.Parallel()
	_, err := doctor(t, machine.Paths{Root: t.TempDir()}, mocks.NewMachine(t), "--fix")

	require.ErrorContains(t, err, "unknown flag: --fix")
}

func TestDoctorFixInstallsThenMeasuresAgain(t *testing.T) {
	t.Parallel()
	paths := wants(t, "install:\n  toolchains: { node: [24.11.0], go: [1.27.1], xcode: ['26.5'] }\n  tools: [ast-grep]\n")
	after := measured()
	after.Toolchains = map[string][]string{"node": {"24.11.0"}, "go": {"1.27.1"}}
	after.Tools = []string{"ast-grep"}
	after.Xcodes = map[string]string{"26.5": "/Applications/Xcode-26.5.app"}
	after.Toolchains["xcode"] = []string{"26.5"}
	var asked machine.Wanted
	installs := machine.Installs{
		UserHas: user(map[string]string{"node": "24.11.0"}),
		Fix: func(ctx context.Context, got machine.Paths, w machine.Wanted, o machine.Observed, has machine.UserHas, progress func(string)) ([]string, error) {
			assert.Equal(t, paths, got)
			assert.Equal(t, measured(), o, "what the Mac had")
			assert.True(t, has(ctx, "node", "24.11.0"), "the toolchains of the user")
			asked = w
			progress("installing ast-grep")
			progress("installing go 1.27.1")
			return []string{"Xcode 26.5: install it in /Applications (Xcode-26.5.app), then colony doctor"}, nil
		},
	}

	out, err := doctorWith(t, paths, remeasured(t, measured(), after), installs, "--fix")

	require.NoError(t, err)
	assert.Equal(t, []string{"ast-grep"}, asked.Install.Tools)
	assert.Contains(t, out, "installing ast-grep\ninstalling go 1.27.1\nmachine: ")
	assert.Contains(t, out, "toolchains of the root: go 1.27.1, node 24.11.0\n", "measured again")
	assert.Contains(t, out, "missing: nothing\nby hand: Xcode 26.5: install it in /Applications (Xcode-26.5.app), then colony doctor\n")
}

func TestDoctorFixAsJSON(t *testing.T) {
	t.Parallel()
	paths := wants(t, "install:\n  tools: [ast-grep]\n")
	installs := machine.Installs{Fix: func(_ context.Context, _ machine.Paths, _ machine.Wanted, _ machine.Observed, _ machine.UserHas, progress func(string)) ([]string, error) {
		progress("installing ast-grep")
		return []string{"by hand"}, errors.New("ast-grep unreachable")
	}}

	out, err := doctorWith(t, paths, remeasured(t, measured(), measured()), installs, "--fix", "--json")

	require.ErrorIs(t, err, machine.ErrMachineIncomplete)
	require.ErrorContains(t, err, "ast-grep unreachable", "why it lacks it")
	assert.Equal(t, cli.ExitFailed, cli.Code(err), "a failed install comes before what lacks")
	var r struct {
		Missing []string `json:"missing"`
		ByHand  []string `json:"by_hand"`
	}
	require.NoError(t, json.NewDecoder(bytes.NewBufferString(out)).Decode(&r), "the steps are not printed among the JSON")
	assert.Equal(t, []string{"ast-grep"}, r.Missing)
	assert.Equal(t, []string{"by hand"}, r.ByHand)
}

func TestDoctorFixThatFails(t *testing.T) {
	t.Parallel()
	paths := wants(t, "install:\n  tools: [maestro]\n")
	installs := machine.Installs{Fix: func(context.Context, machine.Paths, machine.Wanted, machine.Observed, machine.UserHas, func(string)) ([]string, error) {
		return nil, errors.New("maestro could not be upgraded")
	}}

	_, err := doctorWith(t, paths, remeasured(t, measured(), measured()), installs, "--fix")

	require.ErrorContains(t, err, "maestro could not be upgraded")
	assert.Equal(t, cli.ExitFailed, cli.Code(err), "nothing missing, but an install failed")

	m := mocks.NewMachine(t)
	m.EXPECT().Observe(mock.Anything).Return(measured(), nil).Once()
	m.EXPECT().Observe(mock.Anything).Return(machine.Observed{}, errors.New("no sysctl")).Once()
	_, err = doctorWith(t, paths, m, installs, "--fix")
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "the Mac cannot be measured again")
	require.ErrorContains(t, err, "maestro could not be upgraded")
}

func TestDoctorSaysTheToolsBehindTheirPins(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	var asked machine.Paths
	installs := machine.Installs{Behind: func(p machine.Paths) ([]string, error) {
		asked = p
		return []string{"mise"}, nil
	}}

	out, err := doctorWith(t, paths, newMac(t, measured(), nil), installs)

	require.ErrorIs(t, err, machine.ErrMachineIncomplete)
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
	assert.Equal(t, paths, asked)
	assert.Contains(t, out, "missing: mise, behind its pin\n", "colony doctor --fix upgrades it")

	installs.Behind = func(machine.Paths) ([]string, error) { return nil, errors.New("tools unreadable") }
	_, err = doctorWith(t, paths, newMac(t, measured(), nil), installs)
	require.ErrorContains(t, err, "tools unreadable")
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
}
