package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/internal/vars"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// notFound are the errors of what a request names and the Mac does not have.
var notFound = []error{
	env.ErrEnvNotFound, env.ErrUnknownRepo, jobs.ErrNothingRunning, jobs.ErrNotInEnvironment, proc.ErrUnknownProcess,
	mock.ErrUnknownMock, generated.ErrUnknown, fetcher.ErrUnknownFetch,
}

// conflicts are the errors of a request the state of the Mac refuses, as it is now.
var conflicts = []error{
	env.ErrEnvExists, env.ErrRepoExists, env.ErrUncommitted, env.ErrUnpushed, env.ErrEnvBusy, env.ErrBranchCheckedOut, env.ErrLinkTaken, jobs.ErrNotReady,
	generated.ErrConflict, generated.ErrShared,
	device.ErrNotLeased,
}

// refused are the other errors of a request Colony refuses as it is.
var refused = []error{
	env.ErrInvalidName, env.ErrInvalidRepo, env.ErrInvalidBranch, env.ErrInvalidBase, env.ErrInvalidURL,
	env.ErrInvalidWorkspace, env.ErrNotYetSupported, env.ErrDependency, env.ErrUnsafePath, env.ErrNoPorts, env.ErrNoRedis,
	env.ErrInvalidSource, env.ErrInvalidLink,
	colonyfile.ErrNoFile, colonyfile.ErrInvalidFile, colonyfile.ErrProblems,
	run.ErrUnknownCommand, run.ErrArgsRequired, run.ErrInvalidEnvironment, queue.ErrTooLarge,
	toolchain.ErrMissingToolchain, vars.ErrUnresolved, generated.ErrOutOfBounds, generated.ErrUnknownFormat,
	database.ErrNoDatabase, database.ErrInvalidArgument, services.ErrChangedMigration, services.ErrNoSnapshot,
	proc.ErrNeverStarts,
	device.ErrUnknownProfile, device.ErrNoDevices, device.ErrInvalidRequest, device.ErrInvalidValue, device.ErrNoElement,
	device.ErrAmbiguous,
	fetcher.ErrNoFetcher,
}

// failed are the errors of a command that ran and did not go to its end, or failed.
var failed = []error{
	run.ErrTimedOut, run.ErrReplaced, queue.ErrReplaced,
	services.ErrStatementFailed, database.ErrSeed, services.ErrNoAccount,
	proc.ErrCrashed, proc.ErrNotReady, jobs.ErrStopped,
	run.ErrBuildFailed, device.ErrReleased,
}

func isAny(err error, targets []error) bool {
	return slices.ContainsFunc(targets, func(target error) bool { return errors.Is(err, target) })
}

// exitCode is the exit code of colony an error stands for (docs/conventions/go-style.md): 2
// refused, 3 a wait given up, 1 a command stopped before its end, 4 a problem of the Mac.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case isAny(err, notFound), isAny(err, conflicts), isAny(err, refused):
		return cli.ExitRefused
	case errors.Is(err, queue.ErrWaitedTooLong), errors.Is(err, context.DeadlineExceeded):
		return cli.ExitGaveUp
	case isAny(err, failed):
		return cli.ExitFailed
	default:
		return cli.ExitMachine
	}
}

// status is the HTTP status of an error: a client error for a request refused, a gateway timeout
// for a wait given up, a server error for a problem of the Mac.
func status(err error) int {
	switch {
	case isAny(err, notFound):
		return http.StatusNotFound
	case isAny(err, conflicts):
		return http.StatusConflict
	case isAny(err, refused):
		return http.StatusBadRequest
	case errors.Is(err, queue.ErrWaitedTooLong), errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	case isAny(err, failed):
		return http.StatusUnprocessableEntity
	case errors.Is(err, gc.ErrVolumeFull):
		return http.StatusInsufficientStorage
	default:
		return http.StatusInternalServerError
	}
}

// sentinel is the text of an error of Colony: its stable code.
var sentinel = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// MacProblem is the code of an error that names no code of its own: a problem of the Mac.
const MacProblem = "MAC_PROBLEM"

// errorCode is the stable code of an error: the first error of Colony its chain holds, outermost
// first.
func errorCode(err error) string {
	queue := []error{err}
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		if e == nil {
			continue
		}
		if sentinel.MatchString(e.Error()) {
			return e.Error()
		}
		switch u := e.(type) { //nolint:errorlint // walks the chain itself
		case interface{ Unwrap() error }:
			queue = append(queue, u.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, u.Unwrap()...)
		}
	}
	return MacProblem
}
