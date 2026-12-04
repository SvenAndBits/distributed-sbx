package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestDetectMovesDoesNotWarnForMissingAccess(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			rig := newGithubRig(t)
			addGithubConnection(t, rig, "first")
			addGithubConnection(t, rig, "second")
			project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/missing"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.store.SetProjectFavorite(t.Context(), project.ProjectID); err != nil {
				t.Fatal(err)
			}
			before, err := rig.store.Projects(t.Context())
			if err != nil || len(before) != 1 {
				t.Fatalf("project precondition: %+v, %v", before, err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			t.Cleanup(server.Close)
			rig.api.GithubAPI = server.URL
			rig.api.Client = server.Client()
			var logs bytes.Buffer
			// This assertion covers warnings, not info-level acquisition diagnostics.
			rig.api.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			if err := rig.api.refreshProjectMoves(t.Context(), map[string]bool{"github\x00" + GithubWeb: true}, nil); err != nil {
				t.Fatal(err)
			}
			if warned := logs.Len() != 0; warned != (status == http.StatusBadGateway) {
				t.Fatalf("warnings for HTTP %d: %s", status, logs.String())
			}
			after, err := rig.store.Projects(t.Context())
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("missing access changed project identities: %+v, %v", after, err)
			}
		})
	}
}
