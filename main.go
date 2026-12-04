// Command colony is the execution platform for coding agents on one Mac: `colony serve` runs the
// service of its root, which the other commands start on their own when it does not run,
// `colony service install` starts it with the session of the user, `colony validate` checks a
// colony.yaml, `colony guard` tells an agent what to run through Colony and `colony hook` asks it
// for an agent, `colony repo add` and `colony sync` keep the clones of the repositories,
// `colony env` makes and removes their environments, `colony gc` and `colony du` keep the root
// within bounds, `colony doctor` measures the Mac and `colony doctor --fix` installs what it
// lacks, `colony can` says whether it can run the work of a repository, and `colony version`
// prints the version of colony and of the service that runs.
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
	"github.com/hubloo/colony/internal/doctor"
	"github.com/hubloo/colony/internal/doctor/sdkmanager"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/guard"
	"github.com/hubloo/colony/internal/inprocess"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/darwin"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/tool/archive"
	"github.com/hubloo/colony/internal/tool/mise"
	"github.com/hubloo/colony/internal/toolchain/userpath"
	"github.com/hubloo/colony/pkg/kit/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	userHas := doctor.UserToolchains(userpath.New())
	program := cli.Program{
		Name:  "colony",
		Short: "All your coding agents on one Mac, organized like a colony",
		Commands: slices.Concat(
			[]*cobra.Command{
				colonyfile.ValidateCommand(os.Getwd, mock.RouteProblems),
				app.ServeCommand(os.Stderr),
				autostart.Command(launchagent.ForUser),
				env.RepoCommand(inprocess.Environments),
				env.SyncCommand(inprocess.Environments),
				env.Command(inprocess.Environments, os.Getwd),
				gc.Command(inprocess.Collector),
				gc.DuCommand(inprocess.Collector),
				machine.DoctorCommand(machine.LoadPaths, darwin.New, machine.Installs{
					Fix:     doctor.NewFix(archive.ForRoot, mise.ForRoot, sdkmanager.ForRoot),
					Behind:  doctor.NewBehind(archive.ForRoot),
					UserHas: userHas,
				}),
				machine.CanCommand(os.Getwd, machine.LoadPaths, darwin.New, userHas),
			},
			guard.Commands(),
			agenthook.Commands(claudecode.New),
		),
		Components: app.Components,
	}
	code := program.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
