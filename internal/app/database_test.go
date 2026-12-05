package app_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/app"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

func answer(w http.ResponseWriter, status int, msg proto.Message) {
	data, _ := protojson.Marshal(msg)
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func TestTheDatabaseOfColonyDbIsAskedOfTheService(t *testing.T) {
	var asked string
	c := apitest.ServeHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/version" {
			answer(w, http.StatusOK, &colonyv1.GetVersionResponse{ApiVersions: []string{client.APIVersion}})
			return
		}
		body, _ := io.ReadAll(r.Body)
		asked = string(body)
		var req colonyv1.AskDatabaseRequest
		_ = protojson.Unmarshal(body, &req)
		if req.GetAction() == "sql" {
			answer(w, http.StatusOK, &colonyv1.AskDatabaseResponse{Result: " n \n 1\n", Output: "migrated\n"})
			return
		}
		answer(w, http.StatusUnprocessableEntity, &colonyv1.Error{Code: "SEED_FAILED", Message: "SEED_FAILED: default", ExitCode: cli.ExitFailed})
	}))
	db := app.DatabaseOf(c)

	out, err := db.Database(t.Context(), "/w", "sql", "select 1")
	require.NoError(t, err)
	assert.Equal(t, "migrated\n n \n 1\n", out)
	assert.Contains(t, asked, `"folder":"/w"`)

	_, err = db.Database(t.Context(), "/w", "reset", "default")
	assert.Equal(t, cli.ExitFailed, cli.Code(err), "the exit code the service says")
}
