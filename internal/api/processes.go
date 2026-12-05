package api

import (
	"net/http"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hubloo/colony/internal/proc"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// startProcesses starts processes of the environment of a folder, and answers them once ready.
func (a *api) startProcesses(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.StartProcessesRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	started, err := a.jobs.StartProcesses(r.Context(), req.GetFolder(), req.GetName())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.StartProcessesResponse{Processes: processesOf(started)})
}

// listProcesses answers the processes of the environment of a folder.
func (a *api) listProcesses(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.ListProcessesRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	all, err := a.jobs.Processes(req.GetFolder())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.ListProcessesResponse{Processes: processesOf(all)})
}

// processLog answers the end of the log of a process of the environment of a folder.
func (a *api) processLog(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.GetProcessLogRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	text, err := a.jobs.ProcessLog(req.GetFolder(), req.GetName(), int(req.GetLines()))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.GetProcessLogResponse{Text: text})
}

// stopProcesses stops processes of the environment of a folder.
func (a *api) stopProcesses(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.StopProcessesRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	stopped, err := a.jobs.StopProcesses(req.GetFolder(), req.GetName())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.StopProcessesResponse{Stopped: stopped})
}

// processesOf are processes, as the API gives them.
func processesOf(all []proc.Status) []*colonyv1.Process {
	out := make([]*colonyv1.Process, 0, len(all))
	for _, st := range all {
		out = append(out, &colonyv1.Process{
			Name: st.Name, State: st.State, Port: int32(st.Port), Since: timestamppb.New(st.Since), //nolint:gosec // a port fits
			Restarts: int32(st.Restarts), Reason: st.Reason, Log: st.Log, //nolint:gosec // a count fits
		})
	}
	return out
}
