package api_test

import (
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestSavedProjectUsageIncludesDisconnectedNonTopicState(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	ids := map[string]int64{}
	for _, name := range []string{"config", "credential", "catalog"} {
		ids[name] = h.projectID(t, "acme/"+name)
	}
	if _, err := h.store.PutProjectConfig(t.Context(), ids["config"], store.ProjectConfig{YAML: "network: {}\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SetProjectCredential(t.Context(), "private_project_token", store.ProjectCredentialMeta{ProjectID: ids["credential"], Valid: true, Read: true}); err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Projects []api.APIProject `json:"projects"`
	}
	h.call(http.MethodGet, "/api/projects", nil, http.StatusOK, &answer)
	if len(answer.Projects) != len(ids) {
		t.Fatalf("retained project listing: %+v", answer.Projects)
	}
	for name, id := range ids {
		found := false
		for _, project := range answer.Projects {
			if project.ProjectID == id {
				found = true
				if project.Saved != (name != "catalog") {
					t.Errorf("%s saved = %v", name, project.Saved)
				}
			}
		}
		if !found {
			t.Errorf("%s project missing from disconnected listing", name)
		}
	}
}
