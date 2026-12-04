package hublink

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func TestVaultControlCarriesTopicAndGrantNotSourceAuthority(t *testing.T) {
	calls := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Method + " " + r.URL.Path
		switch r.URL.Path {
		case "/vault-profiles":
			if r.URL.Query().Get("topic") != "topic & other" {
				t.Error("topic query was not escaped")
			}
			if err := json.NewEncoder(w).Encode(vault.Status{AccessEpoch: 9, Enabled: true, Grants: []vault.Grant{}}); err != nil {
				t.Error(err)
			}
		case "/vault-token":
			var body struct {
				TopicID     string `json:"topicId"`
				GrantID     string `json:"grantId"`
				AccessEpoch uint64 `json:"accessEpoch"`
			}
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil {
				t.Error(err)
			}
			if body.TopicID != "topic" || body.GrantID != "grant" || body.AccessEpoch != 9 {
				t.Error("wrong authority in token request")
			}
			if _, err := w.Write([]byte(`{"accessToken":"limited","expireTime":"2030-01-01T00:00:00Z"}`)); err != nil {
				t.Error(err)
			}
		case "/vault-network-applied":
			var body struct {
				TopicID     string   `json:"topicId"`
				Generation  uint64   `json:"generation"`
				OperationID string   `json:"operationId"`
				Incarnation string   `json:"incarnation"`
				Hosts       []string `json:"hosts"`
			}
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil {
				t.Error(err)
			}
			if body.TopicID != "topic" || body.Generation != 4 || body.OperationID != "op_restart" || body.Incarnation != "vmi_current" || body.Hosts == nil || len(body.Hosts) != 0 {
				t.Errorf("network report = %+v", body)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	control := &Control{client: server.Client(), baseURL: server.URL}
	status, err := control.VaultProfiles(t.Context(), "topic & other")
	if err != nil || !status.Enabled || status.AccessEpoch != 9 {
		t.Fatalf("status: %+v %v", status, err)
	}
	token, err := control.VaultToken(t.Context(), "topic", "grant", 9)
	if err != nil || token.AccessToken != "limited" || token.ExpiresAt.IsZero() {
		t.Fatalf("derived token response invalid: %v", err)
	}
	if err := control.VaultNetworkApplied(t.Context(), "topic", 4, "op_restart", "vmi_current", nil); err != nil {
		t.Fatal(err)
	}
	got := []string{<-calls, <-calls, <-calls}
	want := []string{"GET /vault-profiles", "POST /vault-token", "POST /vault-network-applied"}
	if !slices.Equal(got, want) {
		t.Fatalf("control routes = %v", got)
	}
}

// A minted secret's refusal is read by status, never by its words: 404 is the
// approval being gone, which withdraws the value from a running VM, and every
// other refusal leaves the value that is serving in place.
func TestSecretTokenTellsAWithdrawnApprovalFromATransientRefusal(t *testing.T) {
	var refuse int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/secret-token" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			TopicID     string `json:"topicId"`
			GrantID     string `json:"grantId"`
			AccessEpoch uint64 `json:"accessEpoch"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			t.Error(err)
		}
		if body.TopicID != "topic" || body.GrantID != "vgr_npm" || body.AccessEpoch != 9 {
			t.Errorf("wrong authority in secret request: %+v", body)
		}
		if refuse != 0 {
			w.WriteHeader(refuse)
			if err := json.NewEncoder(w).Encode(map[string]string{"error": "refused"}); err != nil {
				t.Error(err)
			}
			return
		}
		if _, err := w.Write([]byte(`{"accessToken":"minted","expireTime":"2030-01-01T00:00:00Z"}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	control := &Control{client: server.Client(), baseURL: server.URL}

	token, err := control.SecretToken(t.Context(), "topic", "vgr_npm", 9)
	if err != nil || token.AccessToken != "minted" || token.ExpiresAt.IsZero() {
		t.Fatalf("minted secret response invalid: %+v %v", token, err)
	}

	refuse = http.StatusNotFound
	if _, err := control.SecretToken(t.Context(), "topic", "vgr_npm", 9); !errors.Is(err, vault.ErrSecretWithdrawn) {
		t.Fatalf("404 = %v, want a withdrawn approval", err)
	}
	for _, refuse = range []int{http.StatusConflict, http.StatusServiceUnavailable, http.StatusInternalServerError} {
		_, err := control.SecretToken(t.Context(), "topic", "vgr_npm", 9)
		if err == nil || errors.Is(err, vault.ErrSecretWithdrawn) {
			t.Fatalf("%d = %v, want a transient refusal", refuse, err)
		}
	}
}

// Terraform generation names the topic alone; hubd's refusal reaches the
// caller with its status and message.
func TestVaultTerraformCarriesTopicAndReturnsHubRefusal(t *testing.T) {
	refuse := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/vault-terraform" {
			http.NotFound(w, r)
			return
		}
		var body vault.TerraformRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil || body.TopicID != "tpc_work" {
			t.Errorf("terraform request = %+v, %v", body, err)
		}
		if refuse {
			w.WriteHeader(http.StatusUnprocessableEntity)
			if err := json.NewEncoder(w).Encode(map[string]string{"error": "No terraform.output entries in the configuration"}); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(vault.TerraformResult{Files: []vault.TerraformFile{{Path: "infra/iam.tf", Content: "resource {}\n"}}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	control := &Control{client: server.Client(), baseURL: server.URL}
	files, err := control.VaultTerraform(t.Context(), "tpc_work")
	if err != nil || !slices.Equal(files, []vault.TerraformFile{{Path: "infra/iam.tf", Content: "resource {}\n"}}) {
		t.Fatalf("files = %+v, %v", files, err)
	}
	refuse = true
	_, err = control.VaultTerraform(t.Context(), "tpc_work")
	var refusal *ResponseError
	if !errors.As(err, &refusal) || refusal.StatusCode != http.StatusUnprocessableEntity || refusal.Problem != "No terraform.output entries in the configuration" {
		t.Fatalf("refusal = %v", err)
	}
}
