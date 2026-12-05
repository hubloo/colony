package jobs

import (
	"time"

	"github.com/hubloo/colony/internal/run"
)

// Ordinal is ordinal, for the tests.
var Ordinal = ordinal

// Complete is complete, for the tests.
var Complete = complete

// NewJob is a job of a command of an environment no work runs, for the tests.
func NewJob(env, command string) *Job {
	return newJob("run-1", env, command, time.Now(), func(error) {})
}

// Finish ends a job with what its work returned, for the tests.
func (j *Job) Finish(results []run.Result, err error) { j.finish(results, err) }
