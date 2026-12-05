// Command colony is the execution platform for coding agents on one Mac: `colony serve` runs the
// service of its root, which the other commands start on their own when it does not run,
// `colony service install` starts it with the session of the user, `colony validate` checks a
// colony.yaml, `colony doctor` measures the Mac and `colony doctor --fix` installs what it lacks,
// `colony can` says whether it can run the work of a repository, `colony guard` tells an agent
// what to run through Colony and `colony hook` asks it for an agent, `colony repo add` and
// `colony sync` keep the clones of the repositories, `colony env` makes and removes their
// environments, `colony test`, `colony run` and the other words of the vocabulary run their
// commands, `colony wait` follows one again, `colony queue` shows the queue of the Mac,
// `colony start`, `ps`, `logs` and `stop` drive its processes, `colony db` and `colony data` reach
// the database of an environment, `colony device` leases and drives its simulators and emulators,
// `colony gc` and `colony du` keep the root within bounds, and `colony version` prints the version
// of colony and of the service that runs.
package main

import (
	"context"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/agenthook"
	"github.com/hubloo/colony/internal/agenthook/claudecode"
	"github.com/hubloo/colony/internal/app"
	"github.com/hubloo/colony/internal/autostart"
	"github.com/hubloo/colony/internal/autostart/launchagent"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/doctor"
	"github.com/hubloo/colony/internal/doctor/sdkmanager"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/guard"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/darwin"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/tool/archive"
	"github.com/hubloo/colony/internal/tool/mise"
	"github.com/hubloo/colony/pkg/kit/cli"
	"github.com/hubloo/colony/pkg/kit/config"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	userHas := doctor.UserToolchains(machine.LoadPaths, app.Toolchains)
	program := cli.Program{
		Name:  "colony",
		Short: "All your coding agents on one Mac, organized like a colony",
		Commands: slices.Concat(
			[]*cobra.Command{
				colonyfile.ValidateCommand(os.Getwd, mock.RouteProblems),
				app.ServeCommand(os.Stderr),
				autostart.Command(launchagent.ForUser),
				machine.DoctorCommand(machine.LoadPaths, darwin.New, machine.Installs{
					Fix:     doctor.NewFix(archive.ForRoot, mise.ForRoot, sdkmanager.ForRoot),
					Behind:  doctor.NewBehind(archive.ForRoot),
					UserHas: userHas,
				}),
				machine.CanCommand(os.Getwd, machine.LoadPaths, darwin.New, userHas),
				env.RepoCommand(app.Client),
				env.SyncCommand(app.Client),
				env.Command(app.Client, os.Getwd),
				gc.Command(app.Client),
				gc.DuCommand(app.Client),
				database.Command(os.Getwd, app.Database),
				database.DataCommand(os.Getwd, app.Database),
				mock.Command(app.Client, os.Getwd),
				generated.Command(app.Client, os.Getwd),
				device.Command(app.Devices(), os.Getwd),
			},
			jobs.Commands(jobs.Deps{Open: app.Client, Getwd: os.Getwd, Environ: config.Environ}),
			jobs.ProcessCommands(jobs.Deps{Open: app.Client, Getwd: os.Getwd}),
			guard.Commands(),
			agenthook.Commands(claudecode.New),
		),
		Components: app.Components,
	}
	code := program.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
