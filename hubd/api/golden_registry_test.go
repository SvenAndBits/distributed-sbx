package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

func TestNodeGoldenRegistryTokenUsesCurrentProjectGuestApproval(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	selection := vault.Selection{Enabled: true, Registries: []vault.Registry{{
		Host: "us-docker.pkg.dev", Guest: true,
		GCP: vault.GCPIdentity{ServiceAccount: "older-puller@sample-project.iam.gserviceaccount.com"},
	}}}
	node, setConfig := vaultAPINode(t, h, selection)
	project := h.projectID(t, "acme/golden")
	other := h.projectID(t, "acme/other")
	for _, topic := range []struct {
		id      string
		project int64
	}{{"old", project}, {"new", project}, {"foreign", other}} {
		if _, err := createTestTopic(t.Context(), h.store, store.Topic{ID: topic.id, NodeID: node, ProjectID: topic.project}); err != nil {
			t.Fatal(err)
		}
	}
	vaultAPIReplace(t, h, "old", 0, selection, http.StatusOK)
	selection.Registries[0].GCP.ServiceAccount = "newer-puller@sample-project.iam.gserviceaccount.com"
	setConfig(selection)
	vaultAPIReplace(t, h, "new", 0, selection, http.StatusOK)
	selection.Registries[0].Host = "europe-docker.pkg.dev"
	setConfig(selection)
	vaultAPIReplace(t, h, "foreign", 0, selection, http.StatusOK)
	boundary := &vaultGoogleBoundary{account: "newer-puller@sample-project.iam.gserviceaccount.com", lifetime: "3600s", expiry: time.Now().Add(time.Hour).Truncate(time.Millisecond)}
	withVaultGoogle(t, h, boundary)
	owner := h.reports(node)
	ask := func(nodeProject int64, host string, want int) []byte {
		t.Helper()
		return vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, owner.URL+"/golden-registry-token", mustJSON(t, struct {
			ProjectID int64  `json:"projectId"`
			Host      string `json:"host"`
		}{nodeProject, host}), ""), want)
	}
	var token gcp.Token
	if err := json.Unmarshal(ask(project, "US-DOCKER.PKG.DEV", http.StatusOK), &token); err != nil || token.AccessToken != vaultDerivedToken {
		t.Fatal("golden caller did not receive derived token")
	}
	if vaultAPIGrant(t, vaultAPIStatus(t, h, "new"), vault.BuildGrant).IssuedUntil != store.Stamp(boundary.expiry) || vaultAPIGrant(t, vaultAPIStatus(t, h, "old"), vault.BuildGrant).IssuedUntil != "" {
		t.Fatal("issuance evidence did not select the newest approval")
	}
	ask(project, "europe-docker.pkg.dev", http.StatusNotFound)
	ask(other, "us-docker.pkg.dev", http.StatusNotFound)
	vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, h.reports("another-node").URL+"/golden-registry-token", mustJSON(t, struct {
		ProjectID int64  `json:"projectId"`
		Host      string `json:"host"`
	}{project, "us-docker.pkg.dev"}), ""), http.StatusNotFound)
	// Retiring the older approval leaves only the newer topic as authority.
	vaultAPIReplace(t, h, "old", 1, vault.Selection{}, http.StatusOK)
	view := "/api/topic-views/" + node + "/new"
	vaultAPIBody(t, h.raw(http.MethodPut, view, map[string]bool{"archived": true}), http.StatusOK)
	ask(project, "us-docker.pkg.dev", http.StatusNotFound)
	vaultAPIBody(t, h.raw(http.MethodPut, view, map[string]bool{"archived": false}), http.StatusOK)
	selection.Registries[0].Host = "us-docker.pkg.dev"
	selection.Enabled = false
	vaultAPIReplace(t, h, "new", 1, selection, http.StatusOK)
	ask(project, "us-docker.pkg.dev", http.StatusNotFound)
	selection.Enabled = true
	selection.Registries[0].Guest = false
	setConfig(selection)
	vaultAPIReplace(t, h, "new", 2, selection, http.StatusOK)
	ask(project, "us-docker.pkg.dev", http.StatusNotFound)
	vaultAPIReplace(t, h, "new", 3, vault.Selection{}, http.StatusOK)
	ask(project, "us-docker.pkg.dev", http.StatusNotFound)
	if boundary.mints.Load() != 1 {
		t.Fatal("a refused golden request reached Google")
	}
}

func TestNodeGoldenRegistryTokenFencesEpochChangedDuringMint(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	selection := vaultAPISelection()
	selection.Registries[0].Guest = true
	node, _ := vaultAPINode(t, h, selection)
	project := h.projectID(t, "acme/golden")
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{ID: "golden", NodeID: node, ProjectID: project}); err != nil {
		t.Fatal(err)
	}
	vaultAPIReplace(t, h, "golden", 0, selection, http.StatusOK)
	release := make(chan struct{})
	defer close(release)
	boundary := &vaultGoogleBoundary{account: selection.Registries[0].GCP.ServiceAccount, lifetime: "3600s", expiry: time.Now().Add(time.Hour).Truncate(time.Millisecond), entered: make(chan struct{}, 1), release: release}
	withVaultGoogle(t, h, boundary)
	owner := h.reports(node)
	request := vaultAPIRequest(t, http.MethodPost, owner.URL+"/golden-registry-token", mustJSON(t, struct {
		ProjectID int64  `json:"projectId"`
		Host      string `json:"host"`
	}{project, "us-docker.pkg.dev"}), "")
	finished := vaultAPIAsync(h.client, request)
	select {
	case <-boundary.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("golden mint did not reach Google")
	}
	// Simulate an archive/unarchive fence committed while Google is in flight.
	db := h.database.Raw(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE topic_vault SET access_epoch = access_epoch + 1 WHERE topic_id = 'golden'`); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	vaultAPIAwait(t, t.Context(), finished, http.StatusNotFound)
	if vaultAPIGrant(t, vaultAPIStatus(t, h, "golden"), vault.BuildGrant).IssuedUntil != store.Stamp(boundary.expiry) {
		t.Fatal("fenced minted token lost issuance evidence")
	}
}
