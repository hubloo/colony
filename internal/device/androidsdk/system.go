package androidsdk

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/hubloo/colony/internal/device"
)

// Paths are where the Android SDK of the root keeps its tools, and the folder of its AVDs.
type Paths struct {
	SDK, AVDManager, AVDHome string
}

// JavaHome is the java every tool of the Android SDK runs on, the one colony doctor --fix installs
// the SDK with, from sdkmanager to the emulators of the leases: the first java toolchain the
// configuration of the Mac wants, as find gives it from the toolchains of the root, else the
// user's own ("": the java the environment of the service finds). ok is false when the
// configuration wants no java, which the SDK cannot run without.
func JavaHome(find func(name, version string) (string, bool), wanted []string) (home string, ok bool) {
	if len(wanted) == 0 {
		return "", false
	}
	home, _ = find("java", wanted[0])
	return home, true
}

// Environ is the environment of every tool of the SDK: the one of the service, the SDK, the folder
// of the AVDs, and the java of JavaHome when it is the root's.
func Environ(base []string, p Paths, javaHome string) []string {
	environ := append(slices.Clone(base), "ANDROID_HOME="+p.SDK, "ANDROID_SDK_ROOT="+p.SDK,
		"ANDROID_AVD_HOME="+p.AVDHome, "ANDROID_EMULATOR_HOME="+p.AVDHome)
	if javaHome != "" {
		environ = append(environ, "JAVA_HOME="+javaHome)
	}
	return environ
}

// Detect is the driver of the emulators when the Mac has the SDK (adb, the emulator, avdmanager);
// adb, avdmanager and the emulators all run with the same environment, on the java of JavaHome.
func Detect(base []string, p Paths, javaHome string, timeouts device.Timeouts) (device.Emulator, bool) {
	for _, path := range []string{filepath.Join(p.SDK, "platform-tools", "adb"), filepath.Join(p.SDK, "emulator", "emulator"), p.AVDManager} {
		if _, err := os.Stat(path); err != nil {
			return nil, false
		}
	}
	if err := os.MkdirAll(p.AVDHome, 0o750); err != nil {
		return nil, false
	}
	environ := Environ(base, p, javaHome)
	return New(Config{
		Exec: device.RunTool(environ), Start: RunEmulator(environ),
		SDK: p.SDK, AVDManager: p.AVDManager, AVDHome: p.AVDHome, Timeouts: timeouts,
	}), true
}

type process struct {
	cmd  *exec.Cmd
	done chan struct{}
}

// Kill ends the process group of the emulator.
func (p *process) Kill() error {
	if err := syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill the emulator: %w", err)
	}
	return nil
}

// Done is closed once the emulator has ended.
func (p *process) Done() <-chan struct{} { return p.done }

// RunEmulator is the Start of the emulators: a program run with environ, no shell, in a process
// group of its own, its output in log. It is bound to no request: an emulator runs until it is put
// at rest, or killed by its process.
func RunEmulator(environ []string) Start {
	return func(log, name string, args ...string) (Process, error) {
		if err := os.MkdirAll(filepath.Dir(log), 0o750); err != nil {
			return nil, fmt.Errorf("the log of the emulator: %w", err)
		}
		out, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // the log of an emulator, under the root
		if err != nil {
			return nil, fmt.Errorf("the log of the emulator: %w", err)
		}
		cmd := exec.Command(name, args...) //nolint:gosec,noctx // the emulator of the SDK of the root, no shell, outliving the request
		cmd.Env, cmd.Stdout, cmd.Stderr = environ, out, out
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			_ = out.Close()
			return nil, fmt.Errorf("start the emulator: %w", err)
		}
		p := &process{cmd: cmd, done: make(chan struct{})}
		go func() {
			_ = cmd.Wait()
			_ = out.Close()
			close(p.done)
		}()
		return p, nil
	}
}
