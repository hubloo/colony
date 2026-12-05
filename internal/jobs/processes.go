package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/proc"
)

// ErrNoProcesses is returned when the service runs no processes.
var ErrNoProcesses = errors.New("NO_PROCESSES")

// DefaultLogLines is how many lines of the log of a process colony logs prints when not told.
const DefaultLogLines = 100

// processes finds the environment of a folder for its processes, which count it as asked now.
func (j *Jobs) processes(folder string) (env.Record, error) {
	if j.procs == nil {
		return env.Record{}, fmt.Errorf("%w: this service runs no processes", ErrNoProcesses)
	}
	rec, err := j.Find(folder)
	if err == nil {
		j.procs.Touch(rec.Name)
	}
	return rec, err
}

// StartProcesses is colony start: it starts a process of the environment of a folder, or all
// those of start: auto when name is empty, those of its dependencies first, and returns them once
// they are ready.
func (j *Jobs) StartProcesses(ctx context.Context, folder, name string) ([]proc.Status, error) {
	if _, err := j.processes(folder); err != nil {
		return nil, err
	}
	rec, f, _, err := j.environment(folder)
	if err != nil {
		return nil, err
	}
	e, _, err := j.runEnvironment(rec)
	if err != nil {
		return nil, err
	}
	return j.procs.StartProcesses(ctx, e, f, name) //nolint:wrapcheck // names the process
}

// Processes is colony ps: the processes the environment of a folder started, by name.
func (j *Jobs) Processes(folder string) ([]proc.Status, error) {
	rec, err := j.processes(folder)
	if err != nil {
		return nil, err
	}
	return j.procs.Ps(rec.Name), nil
}

// ProcessLog is colony logs: the last lines of the log of a process of the environment of a
// folder, DefaultLogLines when lines is not positive.
func (j *Jobs) ProcessLog(folder, name string, lines int) (string, error) {
	rec, err := j.processes(folder)
	if err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = DefaultLogLines
	}
	return j.procs.Tail(rec.Name, name, lines) //nolint:wrapcheck // names the process
}

// StopProcesses is colony stop: it stops a process of the environment of a folder, or all of them
// when name is empty, and names those it stopped.
func (j *Jobs) StopProcesses(folder, name string) ([]string, error) {
	rec, err := j.processes(folder)
	if err != nil {
		return nil, err
	}
	return j.procs.Stop(rec.Name, name), nil
}
