package jobs

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hubloo/colony/internal/run"
)

// MaxPending is the most output a job keeps for its followers: past it, the oldest goes, the whole
// output staying in the log of the command.
const MaxPending = 1 << 20

// Truncated stands for the output dropped from what a job keeps, before what a follower is given.
const Truncated = "[colony: output dropped here, the whole of it is in the log of the command]\n"

// End is how a job ended: the results of the commands it ran, and what stopped it, if anything.
type End struct {
	Results []run.Result
	Err     error
}

// Frame is part of what a job gives its followers: output as it comes, then its end.
type Frame struct {
	// Output is output of the job, valid UTF-8: a byte that is not is replaced.
	Output string
	// End is set on the last frame of a job that ended.
	End *End
}

// Followed says how a follow of a job ended.
type Followed int

const (
	// Pending is a job that goes on once the wait of its follower elapsed: it keeps its place.
	Pending Followed = iota
	// Ended is a job that ended, its End sent.
	Ended
	// Lost is a job the service stopped with as it stopped: no end is sent, as from a service
	// gone, so that its follower runs it again.
	Lost
	// Left is a follower that left before any of the above: its context ended, or a frame could
	// not be sent to it.
	Left
)

// FromLast follows a job from where the last follow before stopped: a wait gives the output since
// the last answer.
const FromLast int64 = -1

// Job is a run of a command of an environment the service runs on its own: the request that asked
// it may end, the command keeps its place and runs, and a wait follows it again.
type Job struct {
	// ID names the run: the places and the events of its commands carry it.
	ID string
	// Env and Command name the job: one per command of an environment.
	Env     string
	Command string
	// Started is when the job was asked.
	Started time.Time

	mu sync.Mutex
	// out is the output kept, the last MaxPending bytes of it; base is where it starts in the whole
	// output, and given is the furthest a follow stopped at.
	out   []byte
	base  int64
	given int64
	done  bool
	lost  bool
	end   End
	// changed is closed and replaced each time output comes or the job ends.
	changed chan struct{}
	cancel  context.CancelCauseFunc
	// finished is closed once the work of the job returned.
	finished chan struct{}
}

func newJob(id, env, command string, now time.Time, cancel context.CancelCauseFunc) *Job {
	return &Job{
		ID: id, Env: env, Command: command, Started: now,
		changed: make(chan struct{}), cancel: cancel, finished: make(chan struct{}),
	}
}

// Write keeps the output of the command, its last MaxPending bytes.
func (j *Job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out = append(j.out, p...)
	if over := len(j.out) - MaxPending; over > 0 {
		j.out = append(make([]byte, 0, MaxPending), j.out[over:]...)
		j.base += int64(over)
	}
	j.wake()
	return len(p), nil
}

// wake tells the followers that something changed; the caller holds mu.
func (j *Job) wake() {
	close(j.changed)
	j.changed = make(chan struct{})
}

// Done says whether the job ended.
func (j *Job) Done() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.done
}

func (j *Job) finish(results []run.Result, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.done, j.end = true, End{Results: results, Err: err}
	j.wake()
}

// lose ends the job with the service stopping under it.
func (j *Job) lose() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.done, j.lost = true, true
	j.wake()
}

// next gives the output kept from pos, valid UTF-8, and the position after it: the end of a
// character the command has not written whole yet is left for later, unless the job ended. Output
// dropped before pos is said in its place. The caller holds mu.
func (j *Job) next(pos int64) (string, int64) {
	var text strings.Builder
	pos = min(pos, j.base+int64(len(j.out)))
	if pos < j.base {
		text.WriteString(Truncated)
		pos = j.base
	}
	chunk := j.out[pos-j.base:]
	if !j.done {
		chunk = chunk[:complete(chunk)]
	}
	text.WriteString(strings.ToValidUTF8(string(chunk), string(utf8.RuneError)))
	return text.String(), pos + int64(len(chunk))
}

// complete is the length of the part of p that ends on a whole character, or on bytes no
// character starts with: at most the last three bytes, the start of a character cut short, are
// left out.
func complete(p []byte) int {
	for back := 1; back <= utf8.UTFMax-1 && back <= len(p); back++ {
		i := len(p) - back
		if utf8.RuneStart(p[i]) {
			if !utf8.FullRune(p[i:]) {
				return i
			}
			return len(p)
		}
	}
	return len(p)
}

// Follow sends the output of the job from from (FromLast: where the last follow stopped), until
// it ends, wait elapses or ctx ends; it says which, and the position in the output it reached.
// Output is only counted given once sent: a frame that cannot be sent is not lost, the follower
// leaves, and the next follow from the last gives it again. Followers at once each get the whole
// output from where they start.
func (j *Job) Follow(ctx context.Context, from int64, send func(Frame) error, wait time.Duration) (Followed, int64) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	j.mu.Lock()
	pos := from
	if pos < 0 {
		pos = j.given
	}
	j.mu.Unlock()
	for {
		j.mu.Lock()
		text, after := j.next(pos)
		done, lost, end, changed := j.done, j.lost, j.end, j.changed
		j.mu.Unlock()
		if text != "" {
			if err := send(Frame{Output: text}); err != nil {
				return Left, pos
			}
			pos = after
			j.reached(pos)
		}
		if lost {
			return Lost, pos
		}
		if done {
			if err := send(Frame{End: &end}); err != nil {
				return Left, pos
			}
			return Ended, pos
		}
		select {
		case <-changed:
		case <-deadline.C:
			return Pending, pos
		case <-ctx.Done():
			return Left, pos
		}
	}
}

// reached records that a follower was given the output up to pos.
func (j *Job) reached(pos int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.given = max(j.given, pos)
}
