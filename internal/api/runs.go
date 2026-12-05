package api

import (
	"net/http"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/run"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// frames are the lines of the answer to a run or a wait, in the message of its route.
type frames struct {
	accepted func(*colonyv1.RunAccepted) proto.Message
	output   func(*colonyv1.RunOutput) proto.Message
	pending  func(*colonyv1.RunPending) proto.Message
	end      func(*colonyv1.RunEnd) proto.Message
}

var runFrames = frames{
	accepted: func(a *colonyv1.RunAccepted) proto.Message {
		return &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_Accepted{Accepted: a}}
	},
	output: func(o *colonyv1.RunOutput) proto.Message {
		return &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_Output{Output: o}}
	},
	pending: func(p *colonyv1.RunPending) proto.Message {
		return &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_Pending{Pending: p}}
	},
	end: func(e *colonyv1.RunEnd) proto.Message {
		return &colonyv1.RunCommandResponse{Frame: &colonyv1.RunCommandResponse_End{End: e}}
	},
}

var waitFrames = frames{
	accepted: func(a *colonyv1.RunAccepted) proto.Message {
		return &colonyv1.WaitRunResponse{Frame: &colonyv1.WaitRunResponse_Accepted{Accepted: a}}
	},
	output: func(o *colonyv1.RunOutput) proto.Message {
		return &colonyv1.WaitRunResponse{Frame: &colonyv1.WaitRunResponse_Output{Output: o}}
	},
	pending: func(p *colonyv1.RunPending) proto.Message {
		return &colonyv1.WaitRunResponse{Frame: &colonyv1.WaitRunResponse_Pending{Pending: p}}
	},
	end: func(e *colonyv1.RunEnd) proto.Message {
		return &colonyv1.WaitRunResponse{Frame: &colonyv1.WaitRunResponse_End{End: e}}
	},
}

// runCommand runs a command of the environment of a folder and streams its output, then its end,
// or a pending once the wait of the request elapsed. A run refused before it starts ends at once,
// with its error.
func (a *api) runCommand(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.RunCommandRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	job, err := a.jobs.Run(jobs.Request{
		Folder: req.GetFolder(), Command: req.GetCommand(), Args: req.GetArgs(), NoCache: req.GetNoCache(),
		Passed: run.Passed(req.GetPassed()), On: req.GetOn(),
	})
	a.follow(w, r, job, err, 0, waitOf(req.GetWait()), runFrames)
}

// waitRun follows again a command of the environment of a folder.
func (a *api) waitRun(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.WaitRunRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	job, err := a.jobs.Wait(req.GetFolder(), req.GetCommand())
	from := jobs.FromLast
	if req.From != nil {
		from = max(req.GetFrom(), 0)
	}
	a.follow(w, r, job, err, from, waitOf(req.GetWait()), waitFrames)
}

// waitOf is the wait a request asks, jobs.DefaultWait when it asks none.
func waitOf(d *durationpb.Duration) time.Duration {
	if wait := d.AsDuration(); d != nil && wait > 0 {
		return wait
	}
	return jobs.DefaultWait
}

// follow streams a job to its follower: a first line naming the run, its output from from, then
// its end, or a pending when the wait elapsed. A job lost with the service, or a follower gone,
// ends the stream without an end, as from a service gone. A job refused (err) ends at once.
func (a *api) follow(w http.ResponseWriter, r *http.Request, job *jobs.Job, err error, from int64, wait time.Duration, f frames) {
	out := startStream(w)
	if err != nil {
		if sendErr := out.send(f.end(endOf("", jobs.End{Err: err}))); sendErr != nil {
			a.log.Debug().Err(sendErr).Msg("write the end of a run refused")
		}
		return
	}
	if err := out.send(f.accepted(&colonyv1.RunAccepted{RunId: job.ID, Environment: job.Env, Command: job.Command})); err != nil {
		a.log.Debug().Err(err).Msg("write the start of an answer")
		return
	}
	followed, offset := job.Follow(r.Context(), from, func(frame jobs.Frame) error {
		if frame.End != nil {
			return out.send(f.end(endOf(job.ID, *frame.End)))
		}
		return out.send(f.output(&colonyv1.RunOutput{Text: frame.Output}))
	}, wait)
	if followed != jobs.Pending {
		return
	}
	state, position := a.jobs.State(job)
	pending := &colonyv1.RunPending{State: state, Position: int32(position), RunId: job.ID, Offset: offset} //nolint:gosec // a place in the queue fits
	if err := out.send(f.pending(pending)); err != nil {
		a.log.Debug().Err(err).Msg("write that a run goes on")
	}
}

// endOf is the end of a run, as the API gives it.
func endOf(id string, end jobs.End) *colonyv1.RunEnd {
	out := &colonyv1.RunEnd{RunId: id}
	for _, res := range end.Results {
		out.Results = append(out.Results, resultOf(res))
	}
	if end.Err != nil {
		out.ExitCode = int32(exitCode(end.Err)) //nolint:gosec // an exit code fits
		out.Error = &colonyv1.Error{Code: errorCode(end.Err), Message: end.Err.Error(), ExitCode: out.ExitCode}
		return out
	}
	for _, res := range end.Results {
		if res.ExitCode != 0 {
			out.ExitCode = 1
		}
	}
	return out
}

// resultOf is the result of a command, as the API gives it.
func resultOf(res run.Result) *colonyv1.CommandResult {
	out := &colonyv1.CommandResult{
		Name: res.Name, ExitCode: int32(res.ExitCode), Log: res.Log, Cached: res.Cached, Started: res.Started, //nolint:gosec // an exit code fits
		Duration: durationpb.New(res.Duration), Waited: durationpb.New(res.Waited),
	}
	if !res.At.IsZero() {
		out.CachedAt = timestamppb.New(res.At)
	}
	return out
}

// getQueue answers the queue of the Mac now.
func (a *api) getQueue(w http.ResponseWriter, r *http.Request) {
	a.enc.message(w, r, http.StatusOK, &colonyv1.GetQueueResponse{Queue: jobs.Snapshot(a.queue.Snapshot())})
}

// askDatabase runs an action on the database of the environment of a folder.
func (a *api) askDatabase(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.AskDatabaseRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	var output strings.Builder
	result, err := a.jobs.Database(r.Context(), req.GetFolder(), req.GetAction(), req.GetArg(), &output)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.AskDatabaseResponse{Result: result, Output: output.String()})
}
