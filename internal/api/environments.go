package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/jobs"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// listEnvironments answers the environments of the root, by name.
func (a *api) listEnvironments(w http.ResponseWriter, r *http.Request) {
	records, err := a.envs.Registry.List()
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := &colonyv1.ListEnvironmentsResponse{}
	for _, rec := range records {
		out.Environments = append(out.Environments, jobs.EnvironmentOf(rec))
	}
	a.enc.message(w, r, http.StatusOK, out)
}

// createEnvironment makes an environment. A client that leaves meanwhile takes back what was
// made.
func (a *api) createEnvironment(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.CreateEnvironmentRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	repo, err := env.ParseRepo(req.GetRepository())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	rec, err := a.envs.New(fetcher.Naming(r.Context(), req.GetFetcher()), env.Request{
		Name: req.GetName(), Repo: repo, Branch: req.GetBranch(), Base: req.GetBase(), From: req.GetFrom(),
		Link: req.GetLink(),
	})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.CreateEnvironmentResponse{Environment: jobs.EnvironmentOf(rec)})
}

// getEnvironment answers an environment by its name.
func (a *api) getEnvironment(w http.ResponseWriter, r *http.Request) {
	rec, err := a.envs.Registry.Load(r.PathValue("name"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.GetEnvironmentResponse{Environment: jobs.EnvironmentOf(rec)})
}

// findEnvironment answers the environment whose worktree holds a folder.
func (a *api) findEnvironment(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.FindEnvironmentRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	rec, err := a.jobs.Find(req.GetFolder())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.FindEnvironmentResponse{Environment: jobs.EnvironmentOf(rec)})
}

// removeEnvironment removes an environment, discard=true losing the work it holds. A removal
// goes to its end once started, the client leaving or not: an environment half removed waits for
// the cleanup.
func (a *api) removeEnvironment(w http.ResponseWriter, r *http.Request) {
	discard := false
	if value := r.URL.Query().Get("discard"); value != "" {
		var err error
		if discard, err = strconv.ParseBool(value); err != nil {
			a.enc.error(w, r, http.StatusBadRequest, "INVALID_ARGUMENT", "discard is true or false, not "+strconv.Quote(value))
			return
		}
	}
	ctx := fetcher.Naming(context.WithoutCancel(r.Context()), r.URL.Query().Get("fetcher"))
	if err := a.envs.Remove(ctx, r.PathValue("name"), discard); err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.RemoveEnvironmentResponse{})
}

// addRepository clones a repository, then makes its base/ in the background.
func (a *api) addRepository(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.AddRepositoryRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	repo, err := env.ParseRepo(req.GetRepository())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	url := req.GetUrl()
	if url == "" {
		url = "https://github.com/" + repo.String() + ".git"
	}
	if err := a.envs.AddRepo(fetcher.Naming(r.Context(), req.GetFetcher()), repo, url, req.GetWorkspace()); err != nil {
		a.fail(w, r, err)
		return
	}
	if a.base != nil {
		a.base.Moved(repo)
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.AddRepositoryResponse{})
}

// syncRepository fetches a repository, then moves its base/ in the background when its default
// branch moved.
func (a *api) syncRepository(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.SyncRepositoryRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	repo, err := env.ParseRepo(req.GetRepository())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.envs.Sync(fetcher.Naming(r.Context(), req.GetFetcher()), repo); err != nil {
		a.fail(w, r, err)
		return
	}
	if a.base != nil {
		a.base.Moved(repo)
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.SyncRepositoryResponse{})
}

// collectGarbage runs a pass of the cleanup now, or lists what it would remove.
func (a *api) collectGarbage(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.CollectGarbageRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	out := &colonyv1.CollectGarbageResponse{DryRun: req.GetDryRun()}
	var err error
	if req.GetDryRun() {
		var reconciled, items []gc.Item
		if reconciled, err = a.cleanup.Reconcile(r.Context(), true); err == nil {
			items, err = a.cleanup.Plan(r.Context())
		}
		out.Removals = removalsOf(append(reconciled, items...))
	} else {
		items, freed, passErr := a.cleanup.Pass(context.WithoutCancel(r.Context()))
		err = passErr
		out.Removals, out.FreedBytes = removalsOf(items), freed
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for _, removal := range out.GetRemovals() {
		out.Bytes += removal.GetBytes()
	}
	a.enc.message(w, r, http.StatusOK, out)
}

func removalsOf(items []gc.Item) []*colonyv1.Removal {
	out := make([]*colonyv1.Removal, 0, len(items))
	for _, it := range items {
		out = append(out, &colonyv1.Removal{Path: it.Path, Reason: it.Reason, Bytes: it.Bytes})
	}
	return out
}

// diskUsage answers what the root holds.
func (a *api) diskUsage(w http.ResponseWriter, r *http.Request) {
	usage, err := a.cleanup.Usage()
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := &colonyv1.GetDiskUsageResponse{FreeBytes: usage.Free, TotalBytes: usage.Total}
	for _, p := range usage.Parts {
		out.Parts = append(out.Parts, &colonyv1.DiskPart{Name: p.Name, Bytes: p.Bytes})
	}
	a.enc.message(w, r, http.StatusOK, out)
}
