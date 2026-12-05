package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// RunOptions ask for a command of an environment.
type RunOptions struct {
	// Folder is a folder of the worktree of the environment, absolute: the one the caller works
	// in.
	Folder string
	// Command is the command of colony.yaml (test, a command of extra), or install, or
	// install:update.
	Command string
	Args    []string
	// NoCache runs the command even when the same files passed already.
	NoCache bool
	// Passed are the values of the variables colony.yaml passes, by name: kept in memory by the
	// service for the run alone.
	Passed map[string]string
	// Wait is how long the answer follows the command before it says that it goes on; the
	// default of the service when zero.
	Wait time.Duration
	// Accepted is told the first line of the answer, which names the run, as soon as it comes;
	// nil is told nothing.
	Accepted func(*colonyv1.RunAccepted)
	// On is the profile of the device a command naming devices runs on; the first it names when
	// empty.
	On string
}

// WaitOptions follow again a command of an environment.
type WaitOptions struct {
	// Folder is a folder of the worktree of the environment, absolute.
	Folder string
	// Command is the command, as the run asked it.
	Command string
	// Wait is how long the answer follows the command before it says that it goes on; the
	// default of the service when zero.
	Wait time.Duration
	// From is where in the output of the run to follow from, as a pending gave it
	// (RunPending.offset), 0 for the whole output kept; where the last answer stopped when nil.
	From *int64
	// Accepted is told the first line of the answer, which names the run; nil is told nothing.
	Accepted func(*colonyv1.RunAccepted)
}

// Answer is the last line of the answer to a run or a wait: the end of the run, or, when the wait
// elapsed first, where the command that goes on is.
type Answer struct {
	End     *colonyv1.RunEnd
	Pending *colonyv1.RunPending
}

// Run runs a command of the environment whose worktree holds opts.Folder: its install first when
// its install files changed, then the command in its turn in the queue of the Mac. Its output goes
// to out as it comes; nil writes it nowhere. The command runs in the service, which keeps it running when the answer
// ends: Wait follows it again. A service that went away before the end, stopping the command with
// it, gives ErrServiceLost; nothing runs it again but its caller.
func (c *Client) Run(ctx context.Context, opts RunOptions, out io.Writer) (*Answer, error) {
	req := &colonyv1.RunCommandRequest{
		Folder: opts.Folder, Command: opts.Command, Args: opts.Args, NoCache: opts.NoCache, Passed: opts.Passed, On: opts.On,
	}
	if opts.Wait > 0 {
		req.Wait = durationpb.New(opts.Wait)
	}
	return c.follow(ctx, "/v1/runs", req, out, opts.Accepted, func() frame { return &colonyv1.RunCommandResponse{} })
}

// Wait follows again a command of the environment whose worktree holds opts.Folder, the one that
// runs or ran last: its output since the last answer, or from opts.From, goes to out (nil: nowhere),
// then its end, or where it is when it goes on.
func (c *Client) Wait(ctx context.Context, opts WaitOptions, out io.Writer) (*Answer, error) {
	req := &colonyv1.WaitRunRequest{Folder: opts.Folder, Command: opts.Command, From: opts.From}
	if opts.Wait > 0 {
		req.Wait = durationpb.New(opts.Wait)
	}
	return c.follow(ctx, "/v1/runs/wait", req, out, opts.Accepted, func() frame { return &colonyv1.WaitRunResponse{} })
}

// frame is a line of the answer to a run or a wait.
type frame interface {
	proto.Message
	GetAccepted() *colonyv1.RunAccepted
	GetOutput() *colonyv1.RunOutput
	GetPending() *colonyv1.RunPending
	GetEnd() *colonyv1.RunEnd
}

// follow sends a run or a wait and reads its answer to its last line.
func (c *Client) follow(ctx context.Context, path string, req proto.Message, out io.Writer, accepted func(*colonyv1.RunAccepted), line func() frame) (*Answer, error) {
	if out == nil {
		out = io.Discard
	}
	if err := c.checkAPI(ctx); err != nil {
		return nil, err
	}
	resp, err := c.requestWith(ctx, http.MethodPost, path, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	lines := newLines(resp.Body)
	for {
		f := line()
		if err := lines.next(f); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("follow the command: %w", ctxErr)
			}
			if errors.Is(err, io.EOF) || lost(err) {
				return nil, fmt.Errorf("%w: the service went away before the command ended", ErrServiceLost)
			}
			return nil, fmt.Errorf("%w: %w", ErrServiceLost, err)
		}
		switch {
		case f.GetAccepted() != nil:
			if accepted != nil {
				accepted(f.GetAccepted())
			}
		case f.GetOutput() != nil:
			if _, err := io.WriteString(out, f.GetOutput().GetText()); err != nil {
				return nil, fmt.Errorf("write the output of the command: %w", err)
			}
		case f.GetPending() != nil:
			return &Answer{Pending: f.GetPending()}, nil
		case f.GetEnd() != nil:
			return &Answer{End: f.GetEnd()}, nil
		}
	}
}

// Queue returns the queue of the Mac now: its budget, what runs and what waits, in order.
func (c *Client) Queue(ctx context.Context) (*colonyv1.QueueSnapshot, error) {
	var resp colonyv1.GetQueueResponse
	if err := c.call(ctx, http.MethodGet, "/v1/queue", nil, &resp); err != nil {
		return nil, err
	}
	return resp.GetQueue(), nil
}

// call sends a request whose answer is one message, read into out.
func (c *Client) call(ctx context.Context, method, path string, req, out proto.Message) error {
	if err := c.checkAPI(ctx); err != nil {
		return err
	}
	resp, err := c.requestWith(ctx, method, path, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return readMessage(resp, out)
}
