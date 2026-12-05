package device

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/pkg/kit/cli"
)

// Client sends the requests of colony device to the service.
type Client interface {
	// Device sends a request for the environment of its folder: what the service tells meanwhile
	// goes to progress, and what it answers is returned. A refusal of the service is a
	// *cli.ExitError with its code; any other error is the service not answering.
	Device(ctx context.Context, req Request, progress io.Writer) (string, error)
}

// Command is colony device: it leases and drives the simulators and emulators of the environment
// of the current folder, through the service, which alone installs, opens and reads them.
func Command(client Client, getwd func() (string, error)) *cobra.Command {
	cmd := &cobra.Command{Use: "device", Short: "The simulators and emulators of the environment: lease one, open the app, read and drive its screen"}
	// An action on the device of a profile, named first: what follows the profile is its
	// arguments, a negative longitude among them, never flags.
	action := func(use, short, name string, args cobra.PositionalArgs) *cobra.Command {
		c := &cobra.Command{
			Use:   use,
			Short: short,
			Args:  args,
			RunE: func(cmd *cobra.Command, args []string) error {
				req := Request{Action: name}
				if len(args) > 0 {
					req.Name, req.Args = args[0], args[1:]
				}
				return send(cmd, client, getwd, req)
			},
		}
		c.Flags().SetInterspersed(false)
		return c
	}
	// An action on the screen of a device, the default one or the profile --on names: its
	// arguments are what it acts with, a text or a point that may start with a dash (type -x), so
	// that only --on and the help are read as flags.
	drive := func(use, short, name string, args cobra.PositionalArgs) *cobra.Command {
		c := &cobra.Command{
			Use:                use,
			Short:              short,
			DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, raw []string) error {
				on, rest, help, err := driveArgs(raw)
				if err != nil {
					return &cli.ExitError{Code: cli.ExitRefused, Err: err}
				}
				if help {
					return cmd.Help() //nolint:wrapcheck // the writer's error, as it is
				}
				if err := args(cmd, rest); err != nil {
					return &cli.ExitError{Code: cli.ExitRefused, Err: err}
				}
				return send(cmd, client, getwd, Request{Action: name, Name: on, Args: rest})
			},
		}
		c.Flags().String("on", "", "the profile of the device (the default one when left out)")
		return c
	}
	cmd.AddCommand(
		action("lease [profile]", "Lease a device of a profile of colony.yaml (the default one): erased, booted, the app installed", ActionLease, cobra.MaximumNArgs(1)),
		action("release [profile]", "Give back a device (every one by default): erased, shut down", ActionRelease, cobra.MaximumNArgs(1)),
		action("ls", "The devices of the Mac: those the environment holds, the free ones, their pools", ActionList, cobra.NoArgs),
		action("open [profile]", "Launch the app, reaching the metro of the environment", ActionOpen, cobra.MaximumNArgs(1)),
		action("reinstall [profile]", "Install the app again (built again when its key changed)", ActionReinstall, cobra.MaximumNArgs(1)),
		action("shot [profile]", "A screenshot, in .colony/shots of the worktree: its path, to read", ActionShot, cobra.MaximumNArgs(1)),
		action("logs <profile> [lines]", "The last lines the app logged", ActionLogs, cobra.RangeArgs(1, 2)),
		action("location <profile> <latitude> <longitude>", "Set where the device is", ActionLocation, cobra.ExactArgs(3)),
		drive("ui", "What the screen shows, system alerts included: each element, its label, its id and where a tap lands", ActionUI, cobra.NoArgs),
		drive("tap <label|id|x,y>", "Tap an element of the screen by its id or its label (colony device ui lists them), or a point", ActionTap, cobra.MinimumNArgs(1)),
		drive("type <text>", "Type text in the field that has the focus (tap it first)", ActionType, cobra.MinimumNArgs(1)),
		drive("swipe up|down|left|right", "Swipe across the screen, where the finger goes: up shows what is below", ActionSwipe, cobra.ExactArgs(1)),
		drive("press home|back", "Press the home button, or go back", ActionPress, cobra.ExactArgs(1)),
	)
	return cmd
}

// driveArgs reads the arguments of an action on a screen: --on <profile> (or --on=<profile>) and
// the help wherever they are, every other word an argument, a dash first or not, and every word
// after -- an argument.
func driveArgs(raw []string) (on string, args []string, help bool, err error) {
	args = []string{}
	for i := 0; i < len(raw); i++ {
		switch a := raw[i]; {
		case a == "--":
			return on, append(args, raw[i+1:]...), false, nil
		case a == "-h" || a == "--help":
			return "", nil, true, nil
		case a == "--on":
			if i+1 == len(raw) {
				return "", nil, false, fmt.Errorf("%w: --on names a profile", ErrInvalidRequest)
			}
			i++
			on = raw[i]
		case strings.HasPrefix(a, "--on="):
			on = strings.TrimPrefix(a, "--on=")
		default:
			args = append(args, a)
		}
	}
	return on, args, false, nil
}

func send(cmd *cobra.Command, client Client, getwd func() (string, error), req Request) error {
	wd, err := getwd()
	if err != nil {
		return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("current folder: %w", err)}
	}
	req.Dir = wd
	out := cmd.OutOrStdout()
	answer, err := client.Device(cmd.Context(), req, out)
	if err != nil && cmd.Context().Err() != nil {
		return stopped(out, req)
	}
	if err != nil {
		if _, refused := errors.AsType[*cli.ExitError](err); !refused {
			return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("the service: %w", err)}
		}
		return err
	}
	if _, err := io.WriteString(out, answer); err != nil {
		return fmt.Errorf("write the answer: %w", err)
	}
	return nil
}

// stopped says what goes on once its caller stops following a request (Ctrl-C): a lease, or a new
// install, goes on in the service, which the same command follows again; any other action stops
// with its request.
func stopped(out io.Writer, req Request) error {
	again := strings.TrimSpace("colony device " + req.Action + " " + req.Name)
	if req.Action == ActionLease || req.Action == ActionReinstall {
		_, _ = fmt.Fprintf(out, "\n[colony: the lease goes on in the service]\n→ %s follows it again\n", again)
		return &cli.ExitError{Code: cli.ExitGaveUp, Err: fmt.Errorf("%w: %s", ErrGoesOn, again)}
	}
	return &cli.ExitError{Code: cli.ExitGaveUp, Err: fmt.Errorf("%s: stopped following it", again)}
}
