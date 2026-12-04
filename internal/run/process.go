package run

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const (
	// stopGrace is how long a process group has between SIGTERM and SIGKILL.
	stopGrace = 5 * time.Second
	// outputDelay bounds the read of the output once a line and everything it left are killed:
	// what still holds its output then (a program out of its group that took its mark off) is
	// read no longer.
	outputDelay = time.Second
)

// Strays finds the processes a run left once they left its process group: the daemons a tool
// starts for itself (ibtoold of Xcode, the daemon of Gradle) detach and would outlive the run.
// Each run marks its processes with a variable of its own, which they inherit.
type Strays interface {
	// Marker is a new mark of a run, as the NAME=value line its processes inherit.
	Marker() string
	// Kill kills every process of the user carrying marker in its environment, and says how many.
	Kill(marker string) int
}

// Process is a line Colony runs in a process group of its own, marked: nothing it starts outlives
// it, neither in its group nor out of it.
type Process struct {
	cmd    *exec.Cmd
	marker string
	strays Strays
	output *os.File
	// exited is closed once the program exited, its state in err; copied once its output is read
	// to its end.
	exited chan struct{}
	err    error
	copied chan struct{}
	end    sync.Once
}

// Start starts argv in dir with environ, in a process group of its own, marked by strays, with
// nothing to read; out receives what it and everything it starts write. Its output goes through a
// pipe Colony reads, never one the wait of the program waits for: a child keeping it open never
// keeps the run from ending.
func Start(argv []string, dir string, environ []string, out io.Writer, strays Strays) (*Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("start: nothing to run")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	marker := strays.Marker()
	// No context: stopping it is stopping its group, not its first program alone.
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec,noctx // the command a repository declares
	cmd.Dir = dir
	cmd.Env = append(append(make([]string, 0, len(environ)+1), environ...), marker)
	cmd.Stdout, cmd.Stderr = writer, writer
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	_ = writer.Close()
	if err != nil {
		_ = reader.Close()
		return nil, fmt.Errorf("start: %w", err)
	}
	p := &Process{
		cmd: cmd, marker: marker, strays: strays, output: reader,
		exited: make(chan struct{}), copied: make(chan struct{}),
	}
	go func() {
		defer close(p.copied)
		_, _ = io.Copy(out, reader)
	}()
	go func() {
		defer close(p.exited)
		p.err = cmd.Wait()
	}()
	return p, nil
}

// Pid is the process of the line, the leader of its group.
func (p *Process) Pid() int { return p.cmd.Process.Pid }

// Exited is closed once the program of the line exited, whatever it left running.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// groupPoll is how often Stop looks whether the group of a line is gone.
const groupPoll = 10 * time.Millisecond

// Stop asks the group of the line to stop (SIGTERM), waits until every process of the group
// exited, grace at most, then ends it: what is left is killed. A child cleaning up on SIGTERM gets
// its grace, though its program exited at once.
func (p *Process) Stop(grace time.Duration) {
	_ = syscall.Kill(-p.Pid(), syscall.SIGTERM)
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	tick := time.NewTicker(groupPoll)
	defer tick.Stop()
	for !p.gone() {
		select {
		case <-deadline.C:
			p.End()
			return
		case <-tick.C:
		}
	}
	p.End()
}

// gone says whether the program of the line exited and no process is left in its group.
func (p *Process) gone() bool {
	select {
	case <-p.exited:
	default:
		return false
	}
	return errors.Is(syscall.Kill(-p.Pid(), 0), syscall.ESRCH)
}

// End kills whatever the line left running, in its group and out of it by its mark, then reads
// its output to its end, outputDelay at most once everything it left is killed. Once it returns,
// nothing writes to the output of Start any longer.
func (p *Process) End() {
	p.end.Do(func() {
		_ = syscall.Kill(-p.Pid(), syscall.SIGKILL)
		<-p.exited
		// The group again: a child may have joined it while its program exited.
		_ = syscall.Kill(-p.Pid(), syscall.SIGKILL)
		p.strays.Kill(p.marker)
		timer := time.NewTimer(outputDelay)
		defer timer.Stop()
		select {
		case <-p.copied:
		case <-timer.C:
			_ = p.output.Close()
			<-p.copied
		}
		_ = p.output.Close()
	})
}

// ExitCode is how the program of the line exited, once Exited is closed: its code, or an error
// when it could not be waited for. A program killed by a signal has the code -1.
func (p *Process) ExitCode() (int, error) {
	<-p.exited
	var exit *exec.ExitError
	if errors.As(p.err, &exit) {
		return exit.ExitCode(), nil
	}
	if p.err != nil {
		return -1, fmt.Errorf("run: %w", p.err)
	}
	return 0, nil
}
