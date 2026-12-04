package machine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/client"
	"github.com/hubloo/colony/pkg/kit/cli"
)

func doctor(t *testing.T, paths machine.Paths, m machine.Machine, args ...string) (string, error) {
	t.Helper()
	return doctorWith(t, paths, m, machine.Installs{}, args...)
}

func doctorWith(t *testing.T, paths machine.Paths, m machine.Machine, installs machine.Installs, args ...string) (string, error) {
	t.Helper()
	cmd := machine.DoctorCommand(func() (machine.Paths, error) { return paths, nil }, func(machine.Paths) machine.Machine { return m }, installs)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func measured() machine.Observed {
	o := observed()
	o.OrbStackMemory = 6 * gb
	o.Disk = machine.Disk{Total: 512 * gb, Free: 300 * gb, Filesystem: "apfs"}
	o.Xcodes = map[string]string{"26.6": "/Applications/Xcode.app"}
	return o
}

func TestDoctorSaysWhatTheMacHasAndItsBudget(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Colony(), 0o750))

	out, err := doctor(t, paths, newMac(t, measured(), nil))

	require.NoError(t, err)
	assert.Equal(t, "machine: 10 cores, 32g, disk 300g free of 512g, OrbStack 2.0.4 (6g)\n"+
		"budget: 8.0 cores, 22g for the runs (kept: 2.0 cores, 4g)\n"+
		"root: "+paths.Root+" (apfs)\n"+
		"xcode: 26.6 (/Applications/Xcode.app)\n"+
		"toolchains of the root: node 24.11.0, pnpm 10.33.0\n"+
		"ios runtimes: iOS 26.1\n"+
		"android images: system-images;android-36;google_apis;arm64-v8a\n"+
		"android packages: none\n"+
		"tools: maestro, axe\n"+
		"missing: nothing\n", out)
	assert.FileExists(t, paths.State(), "the measure is kept")
}

func TestDoctorSaysWhatIsSlowerOffAPFS(t *testing.T) {
	t.Parallel()
	o := machine.Observed{CPU: 4, Memory: 8 * gb, Toolchains: map[string][]string{}, Disk: machine.Disk{Filesystem: "exfat"}}
	o.ServicesMemory, o.ServicesCounted, o.OrbStack, o.OrbStackMemory = 2*gb, true, "2.0.4", 8*gb

	out, err := doctor(t, machine.Paths{Root: t.TempDir()}, newMac(t, o, nil))

	require.NoError(t, err)
	assert.Contains(t, out, "OrbStack 2.0.4 (8g, 3g for the services of the root)")
	assert.Contains(t, out, "(exfat)\n  not APFS: the environments, their installs and the builds are copied rather than cloned, slower\n")
	assert.Contains(t, out, "toolchains of the root: none\n")

	o.Disk.Filesystem, o.OrbStack = "", ""
	out, err = doctor(t, machine.Paths{Root: t.TempDir()}, newMac(t, o, nil))
	require.NoError(t, err)
	assert.Contains(t, out, "OrbStack absent")
	assert.Contains(t, out, "(unknown volume)")
}

func TestDoctorPrintsJSON(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}

	out, err := doctor(t, paths, newMac(t, measured(), nil), "--json")

	require.NoError(t, err)
	var r struct {
		Root     string           `json:"root"`
		Observed machine.Observed `json:"observed"`
		Budget   struct {
			CPU    float64 `json:"cpu"`
			Memory string  `json:"memory"`
		} `json:"budget"`
		Reserve struct {
			CPU    float64 `json:"cpu"`
			Memory string  `json:"memory"`
		} `json:"reserve"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	assert.Equal(t, paths.Root, r.Root)
	assert.Equal(t, 10, r.Observed.CPU)
	assert.InDelta(t, 8.0, r.Budget.CPU, 0.001)
	assert.Equal(t, "22g", r.Budget.Memory)
	assert.Equal(t, "4g", r.Reserve.Memory)
}

func TestDoctorExitCodes(t *testing.T) {
	t.Parallel()
	_, err := doctor(t, machine.Paths{Root: t.TempDir()}, newMac(t, machine.Observed{}, errors.New("no sysctl")))
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "the Mac cannot be measured")

	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Colony(), 0o750))
	require.NoError(t, os.WriteFile(paths.Wanted(), []byte("bogus: 1\n"), 0o600))
	_, err = doctor(t, paths, newMac(t, observed(), nil))
	assert.Equal(t, cli.ExitRefused, cli.Code(err), "machine.yaml cannot be read")
	require.ErrorIs(t, err, machine.ErrInvalidMachine)

	cmd := machine.DoctorCommand(func() (machine.Paths, error) { return machine.Paths{}, client.ErrInvalidRoot }, nil, machine.Installs{})
	cmd.SetArgs(nil)
	cmd.SetOut(&bytes.Buffer{})
	err = cmd.ExecuteContext(t.Context())
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "no root to measure")
}

func TestDoctorFailsWhenItCannotPrint(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"--json"}} {
		cmd := machine.DoctorCommand(func() (machine.Paths, error) { return machine.Paths{Root: t.TempDir()}, nil },
			func(machine.Paths) machine.Machine { return newMac(t, measured(), nil) }, machine.Installs{})
		cmd.SetOut(failingWriter{})
		cmd.SetArgs(args)
		require.Error(t, cmd.ExecuteContext(t.Context()), args)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }
