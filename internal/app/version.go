package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
	"github.com/hubloo/colony/pkg/version"
)

// versionTimeout bounds the wait for the version of a service that runs.
const versionTimeout = 5 * time.Second

// Components gives `colony version` the version of the service of the root and of its API when
// the service runs, without starting it: "service v0.1.0 (0123456, go1.27.1), API v1", or
// "service not running".
func Components(ctx context.Context) ([]cli.Component, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err //nolint:wrapcheck // already says what failed
	}
	c, err := client.New(client.Options{Root: cfg.Root})
	if err != nil {
		return nil, err //nolint:wrapcheck // already says what failed
	}
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	got, err := c.Version(ctx)
	switch {
	case errors.Is(err, client.ErrNotRunning):
		return []cli.Component{{Name: "service", Version: "not running"}}, nil
	case got != nil && errors.Is(err, client.ErrIncompatibleAPI):
		return []cli.Component{{Name: "service", Version: describe(got) + " (this colony speaks API " + client.APIVersion + ")"}}, nil
	case err != nil:
		return nil, fmt.Errorf("ask the service its version: %w", err)
	}
	return []cli.Component{{Name: "service", Version: describe(got)}}, nil
}

// describe reads the version of a service as "v0.1.0 (0123456, go1.27.1), API v1".
func describe(v *colonyv1.GetVersionResponse) string {
	build := cli.Describe(version.Build{Version: v.GetVersion(), Commit: v.GetCommit(), Go: v.GetGo()})
	apis := strings.Join(v.GetApiVersions(), ", ")
	if apis == "" {
		apis = "none"
	}
	return build + ", API " + apis
}
