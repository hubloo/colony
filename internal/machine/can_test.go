package machine_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/mocks"
	"github.com/hubloo/colony/pkg/client"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const repository = `version: 1
toolchain: { node: 24.11.0 }
commands:
  lint: { run: pnpm lint, cpu: 1, memory: 1g }
  check: [lint]
`

// repo writes a colony.yaml into a folder of its own, and gives the folder.
func repo(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte(content), 0o600))
	return dir
}

type canRun struct {
	getwd   func() (string, error)
	paths   func() (machine.Paths, error)
	mac     machine.Machine
	userHas machine.UserHas
}

func (c canRun) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if c.paths == nil {
		c.paths = func() (machine.Paths, error) { return machine.Paths{Root: t.TempDir()}, nil }
	}
	cmd := machine.CanCommand(c.getwd, c.paths, func(machine.Paths) machine.Machine { return c.mac }, c.userHas)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestCanRunTheWorkOfARepository(t *testing.T) {
	t.Parallel()
	dir := repo(t, repository)
	wd := func() (string, error) { return dir, nil }

	out, err := canRun{getwd: wd, mac: newMac(t, measured(), nil)}.run(t)
	require.NoError(t, err)
	assert.Equal(t, "this Mac can run "+filepath.Join(dir, colonyfile.FileName)+"\n", out)

	out, err = canRun{getwd: wd, mac: newMac(t, measured(), nil)}.run(t, "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"can":true,"lacks":[]`)
}

func TestCannotRunWhatTheMacLacks(t *testing.T) {
	t.Parallel()
	dir := repo(t, strings.Replace(repository, "24.11.0", "20.19.5", 1))
	wd := func() (string, error) { return dir, nil }

	out, err := canRun{getwd: wd, mac: newMac(t, measured(), nil)}.run(t)

	require.ErrorIs(t, err, machine.ErrCannotRun)
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "a problem of the Mac")
	assert.Contains(t, out, "it lacks:\n  node 20.19.5\n→ add them to the install of machine.yaml, then colony doctor --fix\n")

	out, err = canRun{getwd: wd, mac: newMac(t, measured(), nil), userHas: user(map[string]string{"node": "20.19.5"})}.run(t)
	require.NoError(t, err, "the user's own node is the one pinned")
	assert.Contains(t, out, "this Mac can run")
}

func TestCanRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	_, err := canRun{mac: mocks.NewMachine(t)}.run(t, filepath.Join(t.TempDir(), colonyfile.FileName))
	require.ErrorIs(t, err, colonyfile.ErrNoFile)
	assert.Equal(t, cli.ExitRefused, cli.Code(err))

	_, err = canRun{mac: mocks.NewMachine(t)}.run(t, filepath.Join(repo(t, "version: [\n"), colonyfile.FileName))
	assert.Equal(t, cli.ExitRefused, cli.Code(err), "not YAML")

	_, err = canRun{mac: mocks.NewMachine(t)}.run(t, filepath.Join(repo(t, "version: 2\n"), colonyfile.FileName))
	require.ErrorIs(t, err, colonyfile.ErrProblems)
	assert.Equal(t, cli.ExitRefused, cli.Code(err))

	_, err = canRun{getwd: func() (string, error) { return "", errors.New("gone") }, mac: mocks.NewMachine(t)}.run(t)
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "no current folder")

	wd := func() (string, error) { return repo(t, repository), nil }
	_, err = canRun{getwd: wd, mac: newMac(t, machine.Observed{}, errors.New("no sysctl"))}.run(t)
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "the Mac cannot be measured")

	_, err = canRun{getwd: wd, paths: func() (machine.Paths, error) { return machine.Paths{}, client.ErrInvalidRoot }, mac: mocks.NewMachine(t)}.run(t)
	assert.Equal(t, cli.ExitMachine, cli.Code(err), "no root")
}

func TestCanFailsWhenItCannotPrint(t *testing.T) {
	t.Parallel()
	dir := repo(t, repository)
	for _, args := range [][]string{nil, {"--json"}} {
		cmd := machine.CanCommand(func() (string, error) { return dir, nil }, func() (machine.Paths, error) { return machine.Paths{Root: t.TempDir()}, nil },
			func(machine.Paths) machine.Machine { return newMac(t, measured(), nil) }, nil)
		cmd.SetOut(failingWriter{})
		cmd.SetArgs(args)
		require.Error(t, cmd.ExecuteContext(t.Context()), args)
	}
}
