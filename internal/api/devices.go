package api

import (
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/hubloo/colony/internal/device"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// askDevice runs an action of colony device for the environment of a folder and streams what it
// tells as it goes, then its end: what it gives, or its error. An action refused before it started
// (no environment there, a colony.yaml that does not read) ends at once. A lease, or a new install,
// is the service's: a caller that leaves, or a wait that elapses, stops following it, never the
// lease (LEASE_GOES_ON); any other action stops with its request.
func (a *api) askDevice(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.AskDeviceRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	out := startStream(w)
	progress := &progress{send: func(text string) error {
		return out.send(&colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Output{Output: &colonyv1.DeviceOutput{Text: text}}})
	}}
	accepted := func(environment string) {
		progress.frame(&colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_Accepted{Accepted: &colonyv1.DeviceAccepted{Environment: environment}}}, out)
	}
	text, err := a.jobs.Device(r.Context(), device.Request{
		Dir: req.GetFolder(), Action: req.GetAction(), Name: req.GetName(), Args: req.GetArgs(), Wait: req.GetWait().AsDuration(),
	}, accepted, progress)
	progress.flush()
	end := &colonyv1.DeviceEnd{Text: strings.ToValidUTF8(text, string(utf8.RuneError))}
	if err != nil {
		end.Text = ""
		end.ExitCode = int32(deviceExitCode(err)) //nolint:gosec // an exit code fits
		end.Error = &colonyv1.Error{Code: errorCode(err), Message: strings.ToValidUTF8(err.Error(), string(utf8.RuneError)), ExitCode: end.ExitCode}
	}
	progress.frame(&colonyv1.AskDeviceResponse{Frame: &colonyv1.AskDeviceResponse_End{End: end}}, out)
}

// deviceExitCode is the exit code of colony device for an error: the one of the API for what the
// service refuses before a device is reached (no environment, a colony.yaml that does not read),
// else the one of the devices.
func deviceExitCode(err error) int {
	if isAny(err, notFound) || isAny(err, conflicts) || isAny(err, refused) {
		return exitCode(err)
	}
	return device.ExitCode(err)
}

// progress writes what an action on a device tells as it goes as frames of its stream, valid UTF-8:
// the start of a character cut short waits for its end. It is written from the goroutines of what
// the action runs at once; a frame that cannot be written (the caller gone) drops the rest, never
// failing the action, which its request's end stops.
type progress struct {
	mu      sync.Mutex
	pending []byte
	send    func(text string) error
	gone    bool
}

func (p *progress) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = append(p.pending, b...)
	p.sendLocked(whole(p.pending))
	return len(b), nil
}

// flush sends what is left, a character cut short included.
func (p *progress) flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sendLocked(len(p.pending))
}

func (p *progress) sendLocked(n int) {
	if n == 0 {
		return
	}
	text := strings.ToValidUTF8(string(p.pending[:n]), string(utf8.RuneError))
	p.pending = append(p.pending[:0], p.pending[n:]...)
	if !p.gone && p.send(text) != nil {
		p.gone = true
	}
}

// frame writes a frame of the stream under the lock of the progress, which writes the others.
func (p *progress) frame(msg *colonyv1.AskDeviceResponse, out *stream) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.gone && out.send(msg) != nil {
		p.gone = true
	}
}

// whole is the length of the part of b that ends on a whole character, or on bytes no character
// starts with: at most the last three bytes, the start of a character cut short, are left out.
func whole(b []byte) int {
	for back := 1; back <= utf8.UTFMax-1 && back <= len(b); back++ {
		i := len(b) - back
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return i
			}
			return len(b)
		}
	}
	return len(b)
}
