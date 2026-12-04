package device

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Bounds of the calls to the tools of the devices.
const (
	// DefaultCall bounds a call that answers at once (a tap, a list, a setting).
	DefaultCall = time.Minute
	// DefaultBoot bounds a boot, until the device is up: its first boot after an erase.
	DefaultBoot = 4 * time.Minute
	// DefaultLong bounds a call that moves data: the install of an app, an erase, the making of a
	// device.
	DefaultLong = 5 * time.Minute
	// toolWaitDelay bounds how long a call waits for the output of a child its tool left running,
	// once the tool itself has ended or been killed.
	toolWaitDelay = 5 * time.Second
)

// Timeouts bound every call a driver makes to its tools: none waits for ever on a simulator or an
// emulator that stopped answering.
type Timeouts struct {
	// Call bounds most calls; DefaultCall when zero.
	Call time.Duration
	// Boot bounds a boot; DefaultBoot when zero.
	Boot time.Duration
	// Long bounds the calls moving data; DefaultLong when zero.
	Long time.Duration
}

// WithDefaults fills what t leaves at zero.
func (t Timeouts) WithDefaults() Timeouts {
	if t.Call <= 0 {
		t.Call = DefaultCall
	}
	if t.Boot <= 0 {
		t.Boot = DefaultBoot
	}
	if t.Long <= 0 {
		t.Long = DefaultLong
	}
	return t
}

// Bounded runs a program with exec under bound: past it, the call is cut short and its error says
// so (context.DeadlineExceeded).
func Bounded(ctx context.Context, exec Exec, bound time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	out, err := exec(ctx, name, args...)
	if err != nil && ctx.Err() != nil {
		return out, fmt.Errorf("%s %s: cut short after %s: %w", filepath.Base(name), strings.Join(first(args, 3), " "), bound, ctx.Err())
	}
	return out, err
}

func first(args []string, n int) []string {
	if len(args) > n {
		return args[:n]
	}
	return args
}

// RunTool is the Exec of the tools of the devices: a program run with environ, no shell, in a
// process group of its own, the whole group killed when ctx ends. An exit other than 0 is an
// error holding the output.
func RunTool(environ []string) Exec {
	return func(ctx context.Context, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the tools of the devices, no shell
		cmd.Env = environ
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = toolWaitDelay
		out, err := cmd.CombinedOutput()
		if err != nil {
			if ctx.Err() != nil {
				err = errors.Join(err, ctx.Err())
			}
			return string(out), fmt.Errorf("%s %s: %w: %s", filepath.Base(name), strings.Join(first(args, 3), " "), err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
}
