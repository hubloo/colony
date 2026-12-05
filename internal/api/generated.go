package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/generated"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// listGenerated names the values of the environment of a folder: those of its workspace, and its
// own; never a value.
func (a *api) listGenerated(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.ListGeneratedRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	rec, err := a.jobs.Find(req.GetFolder())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	shared, own, err := generated.NamesOf(r.Context(), a.generated, rec.Workspace, generated.Environment{Name: rec.Name, Created: rec.Created})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.ListGeneratedResponse{Environment: rec.Name, Workspace: rec.Workspace, Shared: shared, Own: own})
}

// rotateGenerated forgets a value, made again at its next need: one a workspace shares when the
// request names the workspace, else one the environment of its folder has of its own.
func (a *api) rotateGenerated(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.RotateGeneratedRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	resp, err := a.rotate(r.Context(), &req)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, resp)
}

func (a *api) rotate(ctx context.Context, req *colonyv1.RotateGeneratedRequest) (*colonyv1.RotateGeneratedResponse, error) {
	name := req.GetName()
	if ws := req.GetWorkspace(); ws != "" {
		repos, err := a.envs.Repos(ws)
		if err != nil {
			return nil, err //nolint:wrapcheck // names what failed
		}
		if len(repos) == 0 {
			return nil, fmt.Errorf("%w: no repository of this Mac is in the workspace %q", env.ErrInvalidWorkspace, ws)
		}
		found, err := generated.RotateWorkspace(ctx, a.generated, ws, name)
		if err != nil {
			return nil, err //nolint:wrapcheck // names what failed
		}
		if !found {
			return nil, fmt.Errorf("%w: the workspace %s shares no value %s made", generated.ErrUnknown, ws, name)
		}
		return &colonyv1.RotateGeneratedResponse{Workspace: ws}, nil
	}
	rec, err := a.jobs.Find(req.GetFolder())
	if err != nil {
		return nil, err //nolint:wrapcheck // names the folder
	}
	found, err := generated.RotateEnv(ctx, a.generated, rec.Workspace, generated.Environment{Name: rec.Name, Created: rec.Created}, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // GENERATED_SHARED says what to run
	}
	if !found {
		return nil, fmt.Errorf("%w: %s has no value %s of its own made", generated.ErrUnknown, rec.Name, name)
	}
	return &colonyv1.RotateGeneratedResponse{Environment: rec.Name, Workspace: rec.Workspace}, nil
}
