package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestMoveResponseReturnsSurvivingProjectAfterCompletedMergeDisappears(t *testing.T) {
	t.Parallel()
	a := catalogAPI(t)
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/projects/7" || r.Header.Get("PRIVATE-TOKEN") != "selected" {
			t.Errorf("unexpected Move metadata request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(gitlab.Project{ID: 7, PathWithNamespace: "new/project", WebURL: server.URL + "/new/project", SSHURLToRepo: "git@source.example:new/project.git", HTTPURLToRepo: server.URL + "/new/project.git"}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	a.Client = server.Client()
	if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL, "selected", 1, "operator", "account"); err != nil {
		t.Fatal(err)
	}
	upstream := int64(7)
	old, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: server.URL, Namespace: "old/project", UpstreamID: &upstream})
	if err != nil {
		t.Fatal(err)
	}
	target, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: server.URL, Namespace: "new/project"})
	if err != nil {
		t.Fatal(err)
	}
	if old.ProjectID == target.ProjectID {
		t.Fatal("fixture requires separate source and unresolved destination rows")
	}
	if err := a.Store.RecordProjectMove(t.Context(), old.ProjectID, target.Namespace, upstream); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/project-moves/"+strconv.FormatInt(old.ProjectID, 10), nil)
	r.SetPathValue("projectId", strconv.FormatInt(old.ProjectID, 10))
	w := httptest.NewRecorder()
	a.moveProject(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("accept merge Move: %d %s", w.Code, w.Body.String())
	}
	var response MoveProjectResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ProjectID != target.ProjectID || len(response.Moves) != 0 {
		t.Fatalf("Move response lost survivor after completion: %s", w.Body.String())
	}
	if _, err := a.Store.Project(t.Context(), old.ProjectID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Move did not merge source identity: %v", err)
	}
	retained, err := a.Store.Project(t.Context(), response.ProjectID)
	if err != nil || retained.Namespace != target.Namespace || retained.UpstreamID == nil || *retained.UpstreamID != upstream {
		t.Fatalf("response is not the surviving project: %+v %v", retained, err)
	}
}
