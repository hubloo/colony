package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/pkg/kit/cli"
	"github.com/hubloo/colony/pkg/version"
)

func program(run func() error) cli.Program {
	return cli.Program{
		Name:  "demo",
		Short: "A demo program",
		Commands: []*cobra.Command{{
			Use:  "run",
			RunE: func(*cobra.Command, []string) error { return run() },
		}},
	}
}

// A test binary records no commit, and no version of its module.
var testBuild = "demo dev (" + runtime.Version() + ")\n"

func TestVersionPrintsTheBuild(t *testing.T) {
	var out, errOut bytes.Buffer

	code := program(nil).Execute(t.Context(), []string{"version"}, &out, &errOut)

	assert.Equal(t, 0, code)
	assert.Equal(t, testBuild, out.String())
	assert.Empty(t, errOut.String())
}

func TestVersionFlagPrintsTheBuild(t *testing.T) {
	for _, flag := range []string{"--version", "-v"} {
		var out bytes.Buffer

		code := program(nil).Execute(t.Context(), []string{flag}, &out, &bytes.Buffer{})

		assert.Equal(t, 0, code, flag)
		assert.Equal(t, testBuild, out.String(), flag)
	}
}

func TestVersionPrintsTheComponentsAfterTheProgram(t *testing.T) {
	p := program(nil)
	p.Components = func(context.Context) ([]cli.Component, error) {
		return []cli.Component{{Name: "engine", Version: "1.2.3"}, {Name: "tool", Version: "absent"}}, nil
	}
	var out bytes.Buffer

	code := p.Execute(t.Context(), []string{"version"}, &out, &bytes.Buffer{})

	assert.Equal(t, 0, code)
	assert.Equal(t, testBuild+"engine 1.2.3\ntool absent\n", out.String())
}

func TestVersionFlagPrintsTheComponentsToo(t *testing.T) {
	p := program(nil)
	p.Components = func(context.Context) ([]cli.Component, error) {
		return []cli.Component{{Name: "engine", Version: "1.2.3"}}, nil
	}
	var out bytes.Buffer

	code := p.Execute(t.Context(), []string{"-v"}, &out, &bytes.Buffer{})

	assert.Equal(t, 0, code)
	assert.Equal(t, testBuild+"engine 1.2.3\n", out.String())
}

func TestVersionPrintsTheProgramWhenTheComponentsCannotBeRead(t *testing.T) {
	p := program(nil)
	p.Components = func(context.Context) ([]cli.Component, error) { return nil, errors.New("broken") }
	var out, errOut bytes.Buffer

	code := p.Execute(t.Context(), []string{"version"}, &out, &errOut)

	assert.Equal(t, 1, code)
	assert.Equal(t, testBuild, out.String())
	assert.Equal(t, "demo: read the versions of the components: broken\n", errOut.String())
}

func TestVersionReportsAComponentItCannotWrite(t *testing.T) {
	p := program(nil)
	p.Components = func(context.Context) ([]cli.Component, error) {
		return []cli.Component{{Name: "engine", Version: "1.2.3"}}, nil
	}
	var errOut bytes.Buffer

	code := p.Execute(t.Context(), []string{"version"}, &failAfter{n: 1}, &errOut)

	assert.Equal(t, 1, code)
	assert.Equal(t, "demo: write the version: closed\n", errOut.String())
}

func TestVersionReportsAWriterThatFails(t *testing.T) {
	var errOut bytes.Buffer

	code := program(nil).Execute(t.Context(), []string{"version"}, failingWriter{}, &errOut)

	assert.Equal(t, 1, code)
	assert.Equal(t, "demo: write the version: closed\n", errOut.String())
}

func TestTheProgramAloneShowsItsHelp(t *testing.T) {
	var out bytes.Buffer

	code := program(nil).Execute(t.Context(), nil, &out, &bytes.Buffer{})

	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "A demo program")
	assert.Contains(t, out.String(), "version")
}

func TestAnUnknownCommandIsRefused(t *testing.T) {
	var errOut bytes.Buffer

	code := program(nil).Execute(t.Context(), []string{"bogus"}, &bytes.Buffer{}, &errOut)

	assert.Equal(t, 1, code)
	assert.Contains(t, errOut.String(), `unknown command "bogus"`)
}

func TestExecuteRunsASubcommand(t *testing.T) {
	ran := false

	code := program(func() error { ran = true; return nil }).
		Execute(t.Context(), []string{"run"}, &bytes.Buffer{}, &bytes.Buffer{})

	assert.Equal(t, 0, code)
	assert.True(t, ran)
}

func TestExecuteReportsAnError(t *testing.T) {
	var errOut bytes.Buffer

	code := program(func() error { return errors.New("broken") }).
		Execute(t.Context(), []string{"run"}, &bytes.Buffer{}, &errOut)

	assert.Equal(t, 1, code)
	assert.Equal(t, "demo: broken\n", errOut.String())
}

func TestExecuteExitsWithTheCodeOfTheError(t *testing.T) {
	var errOut bytes.Buffer
	refused := &cli.ExitError{Code: cli.ExitRefused, Err: errors.New("NOT_ALLOWED")}

	code := program(func() error { return fmt.Errorf("run: %w", refused) }).
		Execute(t.Context(), []string{"run"}, &bytes.Buffer{}, &errOut)

	assert.Equal(t, cli.ExitRefused, code)
	assert.Equal(t, "demo: run: NOT_ALLOWED\n", errOut.String())
}

func TestCode(t *testing.T) {
	gaveUp := &cli.ExitError{Code: cli.ExitGaveUp, Err: errors.New("waited too long")}

	assert.Equal(t, 0, cli.Code(nil))
	assert.Equal(t, cli.ExitFailed, cli.Code(errors.New("tests failed")))
	assert.Equal(t, cli.ExitGaveUp, cli.Code(gaveUp))
	assert.Equal(t, cli.ExitGaveUp, cli.Code(fmt.Errorf("wait: %w", gaveUp)))
	require.EqualError(t, gaveUp, "waited too long")
	require.EqualError(t, errors.Unwrap(gaveUp), "waited too long")
}

func TestDescribeNamesTheCommitWhenThereIsOne(t *testing.T) {
	assert.Equal(t, "v1.0.0 (abc1234, go1.27.1)", cli.Describe(version.Build{Version: "v1.0.0", Commit: "abc1234", Go: "go1.27.1"}))
	assert.Equal(t, "v1.0.0 (go1.27.1)", cli.Describe(version.Build{Version: "v1.0.0", Go: "go1.27.1"}))
}

// failAfter accepts n writes, then fails every other.
type failAfter struct{ n int }

func (f *failAfter) Write(p []byte) (int, error) {
	if f.n == 0 {
		return 0, errors.New("closed")
	}
	f.n--
	return len(p), nil
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }
