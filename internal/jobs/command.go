package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// RunsAgain is how many times a command the service stopped with runs again, once the service
// started again: a few, never for ever on a service that stops on it.
const RunsAgain = 3

// StoppedHint ends what colony wait says of a command the service stopped as it started again:
// stable, for the agents and tools reading it.
const StoppedHint = "→ run the command again (colony wait cannot: it only follows it)"

// RunAgainHint ends what colony says of a command the service stopped as it started again, which
// it does not run again by itself: stable, for the agents and tools reading it.
const RunAgainHint = "→ run the command again (colony runs again by itself only the words of the vocabulary, and a command that had not started)"

// Errors of the command line of the runs.
var (
	// ErrCommandFailed is returned when a command ran and failed.
	ErrCommandFailed = errors.New("COMMAND_FAILED")
	// ErrGoesOn is returned when a command goes on beyond the wait of its request.
	ErrGoesOn = errors.New("COMMAND_GOES_ON")
)

// Opener opens the client of the service for one command.
type Opener func() (*client.Client, error)

// Deps are what the commands of the runs work with.
type Deps struct {
	// Open opens the client of the service.
	Open Opener
	// Getwd gives the folder the command runs in, whose environment runs the command.
	Getwd func() (string, error)
	// Environ is the environment of the caller, from which the variables colony.yaml passes are
	// taken.
	Environ func() []string
	// Wait is how long a command is followed before colony says that it goes on; the default of
	// the service when zero.
	Wait time.Duration
}

// Commands are the commands of the runs: one per word of the vocabulary (colony test), colony
// run, colony install, colony wait and colony queue.
func Commands(d Deps) []*cobra.Command {
	commands := []*cobra.Command{runCommand(d), installCommand(d), waitCommand(d), queueCommand(d)}
	for _, name := range colonyfile.Vocabulary {
		commands = append(commands, shortcut(d, name))
	}
	return commands
}

// noCacheUsage is the usage of --no-cache.
const noCacheUsage = "Run it even when the same files passed already"

// onUsage is the usage of --on.
const onUsage = "The profile of the device a command naming devices runs on (the first it names when left out)"

func runCommand(d Deps) *cobra.Command {
	var noCache bool
	var on string
	cmd := &cobra.Command{
		Use:   "run <command> [--no-cache] [-- args]",
		Short: "Run a command of colony.yaml in the environment of the current folder",
		Long: "Run a command of colony.yaml (a word of the vocabulary, or one of extra) in the environment of the\n" +
			"current folder, through the service: its install first when its install files changed, then the\n" +
			"command in its turn in the queue of the Mac. After --, every argument goes to the command.\n\n" +
			"Exit codes: 0 done; 1 it failed; 2 refused; 3 it goes on beyond the wait (colony wait follows it),\n" +
			"or it waited too long for its place; 4 a problem of the Mac or of the service.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return remoteRun(cmd, d, client.RunOptions{Command: args[0], Args: args[1:], NoCache: noCache, On: on})
		},
	}
	cmd.Flags().BoolVar(&noCache, "no-cache", false, noCacheUsage)
	cmd.Flags().StringVar(&on, "on", "", onUsage)
	return cmd
}

// shortcut is the command of a word of the vocabulary: colony test runs test.
func shortcut(d Deps, name string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   usage(name),
		Short: "Run " + name + " of colony.yaml in the environment of the current folder",
		Long: "Run " + name + " of colony.yaml in the environment of the current folder, through the service. -h or\n" +
			"--help prints this and runs nothing; after --, every argument goes to the command, --help too.",
		// Its arguments go to the command: the flags are read by hand, before them.
		DisableFlagParsing:    true,
		DisableFlagsInUseLine: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if helpAsked(args) {
				return cmd.Help() //nolint:wrapcheck // writes the usage
			}
			opts := client.RunOptions{Command: name}
			args, err := shortcutFlags(&opts, args)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitRefused, Err: err}
			}
			if name == "build" && len(args) == 1 && !strings.HasPrefix(args[0], "-") && isTarget(d, args[0]) {
				// colony build <target>: a target of builds, cloned from base/ when it built it.
				opts.Command = run.BuildPrefix + args[0]
				return remoteRun(cmd, d, opts)
			}
			if len(args) > 0 && args[0] == "--" {
				args = args[1:]
			}
			opts.Args = args
			return remoteRun(cmd, d, opts)
		},
	}
	// Shown by its usage alone: the flags are read by hand.
	cmd.Flags().Bool("no-cache", false, noCacheUsage)
	cmd.Flags().String("on", "", onUsage)
	return cmd
}

// ErrInvalidFlag is returned for a flag of a word of the vocabulary that lacks its value.
var ErrInvalidFlag = errors.New("INVALID_FLAG")

// shortcutFlags reads the flags of a word of the vocabulary, before its arguments: --no-cache, and
// --on <profile> (or --on=<profile>). It gives the arguments after them.
func shortcutFlags(opts *client.RunOptions, args []string) ([]string, error) {
	for len(args) > 0 {
		switch a := args[0]; {
		case a == "--no-cache":
			opts.NoCache, args = true, args[1:]
		case a == "--on":
			if len(args) == 1 || args[1] == "--" {
				return nil, fmt.Errorf("%w: --on names the profile of a device", ErrInvalidFlag)
			}
			opts.On, args = args[1], args[2:]
		case strings.HasPrefix(a, "--on="):
			opts.On, args = strings.TrimPrefix(a, "--on="), args[1:]
		default:
			return args, nil
		}
	}
	return args, nil
}

// usage is the use line of a word of the vocabulary: colony build names a target too.
func usage(name string) string {
	if name == "build" {
		return "build [<target> | --no-cache] [-- args]"
	}
	return name + " [--no-cache] [-- args]"
}

// isTarget says whether name is a target the colony.yaml of the worktree of the current folder
// declares; a file that does not read leaves it to the service, which says what it has.
func isTarget(d Deps, name string) bool {
	folder, err := d.Getwd()
	if err != nil {
		return true
	}
	f := worktreeFile(folder)
	return f == nil || slices.Contains(f.Targets(), name)
}

// helpAsked says whether -h or --help comes before --, after which every argument goes to the
// command.
func helpAsked(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--":
			return false
		case "-h", "--help":
			return true
		}
	}
	return false
}

func installCommand(d Deps) *cobra.Command {
	var update bool
	cmd := &cobra.Command{
		Use:   "install [--update]",
		Short: "Install the dependencies of the environment: cloned from base/, or installed",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name := run.Install
			if update {
				name = run.InstallUpdate
			}
			return remoteRun(cmd, d, client.RunOptions{Command: name})
		},
	}
	cmd.Flags().BoolVar(&update, "update", false, "Install with the lockfile free to change, and keep what it changes (a dependency added)")
	return cmd
}

func waitCommand(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "wait <command>",
		Short: "Follow again a command the environment runs: its output since, then how it ended",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, folder, err := open(d)
			if err != nil {
				return err
			}
			defer c.Close()
			out := cmd.OutOrStdout()
			answer, err := c.Wait(cmd.Context(), client.WaitOptions{Folder: folder, Command: args[0], Wait: d.Wait}, out)
			if errors.Is(err, client.ErrServiceLost) && cmd.Context().Err() == nil {
				// What it ran stopped with it; only the command that started it knows how to run it again.
				_, _ = fmt.Fprintf(out, "\n[colony: the service started again while %s ran; %s stopped with it]\n%s\n", args[0], args[0], StoppedHint)
				return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("%s stopped with the service: %w", args[0], err)}
			}
			return ended(cmd.Context(), out, args[0], answer, err)
		},
	}
}

// open opens the client and reads the current folder.
func open(d Deps) (*client.Client, string, error) {
	folder, err := d.Getwd()
	if err != nil {
		return nil, "", &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("read the current folder: %w", err)}
	}
	c, err := d.Open()
	if err != nil {
		return nil, "", &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	return c, folder, nil
}

// remoteRun runs a command through the service from the current folder, and runs it again when
// the service stopped under it, once it started again.
func remoteRun(cmd *cobra.Command, d Deps, opts client.RunOptions) error {
	c, folder, err := open(d)
	if err != nil {
		return err
	}
	defer c.Close()
	opts.Folder, opts.Wait = folder, d.Wait
	if d.Environ != nil {
		opts.Passed = passed(folder, d.Environ())
	}
	out := &counted{w: cmd.OutOrStdout()}
	answer, err := c.Run(cmd.Context(), opts, out)
	// The service stopped under it, and what it ran with it: once started again, it runs again a
	// command of the vocabulary, which may run twice, or one that never started; another (a command
	// of extra, an install) is its caller's to run again.
	again := slices.Contains(colonyfile.Vocabulary, opts.Command)
	for tries := 0; tries < RunsAgain && errors.Is(err, client.ErrServiceLost) && cmd.Context().Err() == nil; tries++ {
		if !again && out.n > 0 {
			_, _ = fmt.Fprintf(out, "\n[colony: the service started again while %s ran; %s stopped with it]\n%s\n", opts.Command, opts.Command, RunAgainHint)
			return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("%s stopped with the service: %w", opts.Command, err)}
		}
		_, _ = fmt.Fprintf(out, "\n[colony: the service started again while %s ran; %s runs again]\n", opts.Command, opts.Command)
		out.n = 0
		answer, err = c.Run(cmd.Context(), opts, out)
	}
	return ended(cmd.Context(), out, opts.Command, answer, err)
}

// counted counts what was written through it.
type counted struct {
	w io.Writer
	n int
}

func (c *counted) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += n
	return n, err //nolint:wrapcheck // the writer of the command, as it is
}

// passed are the values of the variables the colony.yaml of the worktree of folder passes, taken
// from environ: the names any of its commands passes, those the caller has.
func passed(folder string, environ []string) map[string]string {
	f := worktreeFile(folder)
	if f == nil {
		return nil
	}
	names := slices.Clone(f.Pass)
	for _, commands := range []map[string]colonyfile.Command{f.Commands, f.Extra} {
		for _, c := range commands {
			names = append(names, c.Pass...)
		}
	}
	values := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if ok && slices.Contains(names, name) {
			values[name] = value
		}
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

// worktreeFile is the colony.yaml nearest folder, in it or in one of its parents: the one of the
// worktree it is in. nil when none reads.
func worktreeFile(folder string) *colonyfile.File {
	for dir := folder; ; dir = filepath.Dir(dir) {
		data, err := os.ReadFile(filepath.Join(dir, colonyfile.FileName)) //nolint:gosec // the colony.yaml of the worktree of the caller
		if err == nil {
			f, err := colonyfile.Parse(data)
			if err != nil {
				return nil
			}
			return f
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

// ended says how a command ended, or that it goes on, and gives the exit code it stands for. A
// caller that stops following (Ctrl-C) leaves the command running in the service.
func ended(ctx context.Context, out io.Writer, name string, answer *client.Answer, err error) error {
	if err != nil && ctx.Err() != nil {
		_, _ = fmt.Fprintf(out, "\n[colony: %s goes on in the service]\n→ colony wait %s (follows it again; running it again would start it over)\n", name, name)
		return &cli.ExitError{Code: cli.ExitGaveUp, Err: fmt.Errorf("%w: %s", ErrGoesOn, name)}
	}
	if err != nil {
		return &cli.ExitError{Code: client.ExitCode(err), Err: err}
	}
	if answer.Pending != nil {
		if err := write(out, fmt.Sprintf("%s: still %s\n→ colony wait %s (follows it again; running it again would start it over)\n",
			name, answer.Pending.GetState(), name)); err != nil {
			return err
		}
		return &cli.ExitError{Code: cli.ExitGaveUp, Err: fmt.Errorf("%w: %s", ErrGoesOn, name)}
	}
	end := answer.End
	if err := summary(out, end.GetResults()); err != nil {
		return err
	}
	if e := end.GetError(); e != nil {
		code := int(end.GetExitCode())
		if code == 0 {
			code = cli.ExitMachine
		}
		return &cli.ExitError{Code: code, Err: errors.New(e.GetMessage())}
	}
	for _, res := range end.GetResults() {
		if res.GetExitCode() != 0 {
			return &cli.ExitError{Code: cli.ExitFailed, Err: fmt.Errorf("%w: %s exited %d", ErrCommandFailed, res.GetName(), res.GetExitCode())}
		}
	}
	return nil
}

// summary writes a line per command run: how it ended, how long it took and waited, its log.
func summary(w io.Writer, results []*colonyv1.CommandResult) error {
	var b strings.Builder
	for _, res := range results {
		took := res.GetDuration().AsDuration().Seconds()
		if res.GetCached() {
			_, _ = fmt.Fprintf(&b, "%s: ok, cached (the same files passed in %.1fs)  log: %s\n", res.GetName(), took, res.GetLog())
			continue
		}
		state := "ok"
		if res.GetExitCode() != 0 {
			state = fmt.Sprintf("failed (exit %d)", res.GetExitCode())
		}
		waited := ""
		if w := res.GetWaited().AsDuration(); w >= time.Second {
			waited = fmt.Sprintf(", waited %.0fs", w.Seconds())
		}
		_, _ = fmt.Fprintf(&b, "%s: %s (%.1fs%s)  log: %s\n", res.GetName(), state, took, waited, res.GetLog())
	}
	return write(w, b.String())
}

func queueCommand(d Deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "queue",
		Short: "What runs and what waits on this Mac",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := d.Open()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			defer c.Close()
			q, err := c.Queue(cmd.Context())
			if err != nil {
				return &cli.ExitError{Code: client.ExitCode(err), Err: err}
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), q)
			}
			return write(cmd.OutOrStdout(), describeQueue(q, time.Now()))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the queue as JSON")
	return cmd
}

// describeQueue writes the budget of the queue, then a line per run, running first, waiting in
// order.
func describeQueue(q *colonyv1.QueueSnapshot, now time.Time) string {
	var b strings.Builder
	provisional := ""
	if q.GetProvisional() {
		provisional = " (provisional: the Mac is being measured)"
	}
	_, _ = fmt.Fprintf(&b, "budget: %.1f of %.1f cores, %s of %s%s\n", q.GetUsed().GetCpu(), q.GetBudget().GetCpu(),
		colonyfile.Memory(q.GetUsed().GetMemoryBytes()), colonyfile.Memory(q.GetBudget().GetMemoryBytes()), provisional)
	line := func(state string, r *colonyv1.Run) {
		_, _ = fmt.Fprintf(&b, "%s%s %s  %.1f cores %s  for %s\n", state, r.GetEnvironment(), r.GetCommand(), r.GetCpu(),
			colonyfile.Memory(r.GetMemoryBytes()), now.Sub(r.GetSince().AsTime()).Round(time.Second))
	}
	for _, r := range q.GetRunning() {
		line("running  ", r)
	}
	for i, r := range q.GetWaiting() {
		line(fmt.Sprintf("waiting  %d. ", i+1), r)
	}
	if len(q.GetRunning())+len(q.GetWaiting()) == 0 {
		b.WriteString("nothing runs nor waits\n")
	}
	return b.String()
}

// marshal writes the messages of the API as the API does: the names of the schema, every field.
var marshal = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

// printJSON writes a message of the API as one line of JSON, as the API writes it.
func printJSON(w io.Writer, msg proto.Message) error {
	data, err := marshal.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode the output: %w", err)
	}
	return write(w, string(data)+"\n")
}

func write(w io.Writer, s string) error {
	if _, err := io.WriteString(w, s); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}
	return nil
}
