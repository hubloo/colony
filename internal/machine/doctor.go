package machine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/pkg/kit/cli"
)

// DoctorCommand is colony doctor: it measures this Mac through the Machine newMachine gives for
// the root loadPaths reads, keeps the measure, and says what the Mac has, the budget it leaves to
// the runs, and what it lacks of what machine.yaml wants installed, the toolchains the user has
// counted (installs.UserHas) and the tools behind their pins among it (installs.Behind). With
// --fix, it first installs what it lacks (installs.Fix). It prints its report whatever it exits
// with: 1 when an install failed, 2 when machine.yaml cannot be read, 4 when the Mac cannot be
// measured or lacks something.
func DoctorCommand(loadPaths func() (Paths, error), newMachine func(Paths) Machine, installs Installs) *cobra.Command {
	var asJSON, fix bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Measure this Mac and say what it has, the budget it leaves to the runs and what it lacks",
		Long: "Measure this Mac (its cores, memory and disk, OrbStack, Xcode, the runtimes and the tools of the root),\n" +
			"keep the measure in " + StateFile + ", and say the budget left to the runs: the cores and the memory\n" +
			"less the reserve of " + WantedFile + " and what OrbStack takes; then what the Mac lacks of what\n" +
			WantedFile + " wants installed. --fix installs it first, as far as Colony can.\n\n" +
			"The report is printed whatever the exit code. Exit codes: 0 measured, nothing lacking; 1 an install\n" +
			"failed; 2 " + WantedFile + " cannot be read; 4 the Mac cannot be measured, or lacks what " + WantedFile + "\n" +
			"wants (" + ErrMachineIncomplete.Error() + ").",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := loadPaths()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			m := newMachine(paths)
			observed, wanted, err := measure(cmd, m, paths)
			if err != nil {
				return err
			}
			var byHand []string
			var fixErr error
			if fix {
				byHand, fixErr = installs.Fix(cmd.Context(), paths, wanted, observed, installs.UserHas, func(step string) {
					if !asJSON {
						_, _ = fmt.Fprintln(cmd.OutOrStdout(), step)
					}
				})
				if observed, wanted, err = measure(cmd, m, paths); err != nil {
					return errors.Join(err, fixErr)
				}
			}
			budget := Budget(wanted, observed)
			r := doctorReport{
				Root:     paths.Root,
				Observed: observed,
				Budget:   amount{CPU: budget.CPU, Memory: budget.Memory.String()},
				Reserve:  amount{CPU: wanted.Reserve.CPU, Memory: wanted.Reserve.Memory.String()},
				Missing:  Missing(wanted, observed.WithUser(cmd.Context(), wanted.Install.Toolchains, installs.UserHas)),
				ByHand:   byHand,
			}
			if installs.Behind != nil {
				behind, err := installs.Behind(paths)
				if err != nil {
					return &cli.ExitError{Code: cli.ExitMachine, Err: errors.Join(err, fixErr)}
				}
				for _, name := range behind {
					r.Missing = append(r.Missing, name+", behind its pin")
				}
			}
			if r.Missing == nil {
				r.Missing = []string{}
			}
			if asJSON {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(r); err != nil {
					return fmt.Errorf("print: %w", err)
				}
			} else if err := printDoctor(cmd.OutOrStdout(), r); err != nil {
				return err
			}
			var incomplete error
			if len(r.Missing) > 0 {
				incomplete = fmt.Errorf("%w: %s", ErrMachineIncomplete, strings.Join(r.Missing, ", "))
			}
			switch {
			case fixErr != nil:
				// A failed install comes first: what is left by hand is no failure.
				return &cli.ExitError{Code: cli.ExitFailed, Err: errors.Join(fixErr, incomplete)}
			case incomplete != nil:
				return &cli.ExitError{Code: cli.ExitMachine, Err: incomplete}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the result as JSON")
	if installs.Fix != nil {
		cmd.Flags().BoolVar(&fix, "fix", false,
			"Install first what "+WantedFile+" wants and the Mac lacks, under the root (Xcode and the iOS runtimes are said, installed by hand)")
	}
	return cmd
}

// measure measures the Mac as colony doctor ends on it: 2 when machine.yaml cannot be read, 4
// when the Mac cannot be measured.
func measure(cmd *cobra.Command, m Machine, paths Paths) (Observed, Wanted, error) {
	observed, wanted, err := Measure(cmd.Context(), m, paths)
	switch {
	case errors.Is(err, ErrInvalidMachine):
		return Observed{}, Wanted{}, &cli.ExitError{Code: cli.ExitRefused, Err: err}
	case err != nil:
		return Observed{}, Wanted{}, &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	return observed, wanted, nil
}

type doctorReport struct {
	Root     string   `json:"root"`
	Observed Observed `json:"observed"`
	Budget   amount   `json:"budget"`
	Reserve  amount   `json:"reserve"`
	// Missing is what machine.yaml wants installed and the Mac lacks.
	Missing []string `json:"missing"`
	// ByHand is what --fix does not install, and how the user does.
	ByHand []string `json:"by_hand,omitempty"`
}

type amount struct {
	CPU    float64 `json:"cpu"`
	Memory string  `json:"memory"`
}

func printDoctor(w io.Writer, r doctorReport) error {
	o := r.Observed
	orbstack := "OrbStack absent"
	if o.OrbStack != "" {
		orbstack = fmt.Sprintf("OrbStack %s (%s)", o.OrbStack, o.OrbStackMemory)
		if o.ServicesCounted {
			orbstack = fmt.Sprintf("OrbStack %s (%s, %s for the services of the root)", o.OrbStack, o.OrbStackMemory, o.OrbStackTakes())
		}
	}
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "machine: %d cores, %s, disk %s free of %s, %s\n",
		o.CPU, o.Memory, o.Disk.Free, o.Disk.Total, orbstack)
	_, _ = fmt.Fprintf(&b, "budget: %.1f cores, %s for the runs (kept: %.1f cores, %s)\n",
		r.Budget.CPU, r.Budget.Memory, r.Reserve.CPU, r.Reserve.Memory)
	_, _ = fmt.Fprintf(&b, "root: %s (%s)\n", r.Root, orUnknown(o.Disk.Filesystem))
	if !o.Disk.APFS() {
		b.WriteString("  not APFS: the environments, their installs and the builds are copied rather than cloned, slower\n")
	}
	line(&b, "xcode", xcodes(o.Xcodes))
	line(&b, "toolchains of the root", toolchains(o.Toolchains))
	line(&b, "ios runtimes", o.IOSRuntimes)
	line(&b, "android images", o.AndroidImages)
	line(&b, "android packages", o.AndroidPackages)
	line(&b, "tools", o.Tools)
	if len(r.Missing) == 0 {
		b.WriteString("missing: nothing\n")
	} else {
		b.WriteString("missing: " + strings.Join(r.Missing, ", ") + "\n")
	}
	for _, step := range r.ByHand {
		b.WriteString("by hand: " + step + "\n")
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("print: %w", err)
	}
	return nil
}

// xcodes writes each version of Xcode with its app: 26.6 (/Applications/Xcode.app).
func xcodes(apps map[string]string) []string {
	var all []string
	for _, version := range slices.Sorted(maps.Keys(apps)) {
		all = append(all, version+" ("+apps[version]+")")
	}
	return all
}

// toolchains writes each toolchain of the root with its versions, Xcode apart: node 20.19.5
// 24.11.0.
func toolchains(found map[string][]string) []string {
	var all []string
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if name != "xcode" && len(found[name]) > 0 {
			all = append(all, name+" "+strings.Join(found[name], " "))
		}
	}
	return all
}

func line(b *strings.Builder, label string, items []string) {
	if len(items) == 0 {
		b.WriteString(label + ": none\n")
		return
	}
	b.WriteString(label + ": " + strings.Join(items, ", ") + "\n")
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown volume"
	}
	return s
}
