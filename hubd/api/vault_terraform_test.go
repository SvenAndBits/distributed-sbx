package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// These tests run the node-facing route against a real store, the hub's real
// composition and a loopback node answering /sandbox-file. The CLI-to-node
// round trip is covered by the e2e suite.

const (
	terraformProject  = "acme/payments-api"
	terraformOperator = "operator@example.test"
	terraformCheckout = `integrations:
  profiles:
    dev:
      gcp:
        serviceAccount: developer@sample-project.iam.gserviceaccount.com
      terraform:
        output: infra/iam.tf
`
)

// terraformHub is a hub with one online node whose checkout files are keyed by
// topic id, and a GitHub project with verified metadata.
type terraformHub struct {
	*hub
	node     *node
	reports  *httptest.Server
	project  int64
	checkout map[string]protocol.SandboxFile
}

func newTerraformHub(t *testing.T) *terraformHub {
	t.Helper()
	h := newHub(t, "")
	h.useProjectMetadata(t, terraformProject, 71)
	th := &terraformHub{hub: h, project: h.projectID(t, terraformProject), checkout: map[string]protocol.SandboxFile{}}
	th.node = h.online("terraform node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		topic, found := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/topics/"), "/sandbox-file")
		if r.Method != http.MethodGet || !found {
			t.Errorf("unexpected node request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("dir") != "/work" || r.URL.Query().Get("namespace") != terraformProject {
			t.Errorf("checkout read did not name the topic's checkout and project: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(th.checkout[topic]); err != nil {
			t.Error(err)
		}
	}))
	th.reports = h.reports(th.node.record.ID)
	return th
}

func (th *terraformHub) topic(t *testing.T, id string, project int64, checkout string) {
	t.Helper()
	if _, err := createTestTopic(t.Context(), th.store, store.Topic{
		ID: id, NodeID: th.node.record.ID, Name: id, ProjectID: project, Dir: "/work",
	}); err != nil {
		t.Fatalf("create fixture topic: %v", err)
	}
	if checkout != "" {
		th.checkout[id] = protocol.SandboxFile{Present: true, Bytes: []byte(checkout)}
	}
}

func (th *terraformHub) connectGoogle(t *testing.T) store.GoogleStatus {
	t.Helper()
	configured, err := th.store.ConfigureGoogle(t.Context(), "vault-client-fixture", vaultClientSecret)
	if err != nil {
		t.Fatal(err)
	}
	connected, err := th.store.AuthorizeGoogle(t.Context(), configured.Revision, "operator-subject", terraformOperator, vaultRefreshToken)
	if err != nil || !connected.Connected {
		t.Fatalf("authorize Google: %+v, %v", connected, err)
	}
	return connected
}

func requestTerraform(t *testing.T, server *httptest.Server, client *http.Client, topic string, want int) []byte {
	t.Helper()
	body := mustJSON(t, vault.TerraformRequest{TopicID: topic})
	return vaultAPIDo(t, client, vaultAPIRequest(t, http.MethodPost, server.URL+"/vault-terraform", body, ""), want)
}

func (th *terraformHub) files(t *testing.T, topic string) []vault.TerraformFile {
	t.Helper()
	var result vault.TerraformResult
	if err := json.Unmarshal(requestTerraform(t, th.reports, th.client, topic, http.StatusOK), &result); err != nil {
		t.Fatal(err)
	}
	return result.Files
}

func (th *terraformHub) refused(t *testing.T, topic string, want int) string {
	t.Helper()
	var problem auth.Problem
	if err := json.Unmarshal(requestTerraform(t, th.reports, th.client, topic, want), &problem); err != nil {
		t.Fatal(err)
	}
	return problem.Error
}

func assertTerraformFile(t *testing.T, files []vault.TerraformFile, path string, contains ...string) {
	t.Helper()
	if len(files) != 1 || files[0].Path != path {
		t.Fatalf("files = %+v, want one at %s", files, path)
	}
	for _, text := range contains {
		if !strings.Contains(files[0].Content, text) {
			t.Fatalf("%s does not contain %q:\n%s", path, text, files[0].Content)
		}
	}
}

func TestNodeVaultTerraformAppliesTheProjectLayer(t *testing.T) {
	t.Parallel()
	th := newTerraformHub(t)
	th.connectGoogle(t)
	th.topic(t, "top_sandbox", th.project, terraformCheckout)
	if _, err := th.store.PutProjectConfig(t.Context(), th.project, store.ProjectConfig{YAML: `integrations:
  profiles:
    dev:
      terraform:
        output: platform/dev.tf
`}); err != nil {
		t.Fatal(err)
	}
	assertTerraformFile(t, th.files(t, "top_sandbox"), "platform/dev.tf", "developer@sample-project.iam.gserviceaccount.com")
}

func TestNodeVaultTerraformRendersASandboxedTopic(t *testing.T) {
	t.Parallel()
	th := newTerraformHub(t)
	th.connectGoogle(t)
	th.topic(t, "top_sandbox", th.project, terraformCheckout)
	assertTerraformFile(t, th.files(t, "top_sandbox"), "infra/iam.tf",
		"developer@sample-project.iam.gserviceaccount.com", "user:"+terraformOperator, "roles/iam.serviceAccountTokenCreator")
}

// Only the recorded email is used, so a grant Google invalidated does not
// block generation.
func TestNodeVaultTerraformServesAConnectionThatNeedsReconnecting(t *testing.T) {
	t.Parallel()
	th := newTerraformHub(t)
	connected := th.connectGoogle(t)
	if err := th.store.RequireGoogleReauthentication(t.Context(), connected.Revision); err != nil {
		t.Fatal(err)
	}
	status, err := th.store.GoogleStatus(t.Context())
	if err != nil || !status.ReconnectRequired {
		t.Fatalf("Google status = %+v, %v; want reconnect required", status, err)
	}
	th.topic(t, "top_sandbox", th.project, terraformCheckout)
	assertTerraformFile(t, th.files(t, "top_sandbox"), "infra/iam.tf", "user:"+terraformOperator)
}

func TestNodeVaultTerraformRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		project  bool
		checkout string
		google   bool
		// noRepositoryCredentials removes the GitHub account that serves project metadata.
		noRepositoryCredentials bool
		want                    string
	}{
		{name: "ad-hoc topic", checkout: terraformCheckout, google: true, want: "Terraform generation requires a topic with a project"},
		{name: "no configuration", project: true, google: true, want: "No sandbox configuration in the checkout or hub"},
		{
			name: "invalid checkout file", project: true, google: true,
			checkout: strings.Replace(terraformCheckout, "      terraform:\n        output: infra/iam.tf\n", "        create: true\n", 1),
			// The composition's own validation message, passed through.
			want: "sandbox configuration: integrations: profiles[dev].terraform.output: required when create or bindings request Terraform setup",
		},
		{name: "no terraform outputs", project: true, google: true, checkout: "network: {}\n", want: "No terraform.output entries in the configuration"},
		{name: "Google not connected", project: true, checkout: terraformCheckout, want: "Connect a Google account in the hub before generating Terraform"},
		{
			name: "repository metadata unavailable", project: true, google: true, checkout: terraformCheckout, noRepositoryCredentials: true,
			want: "repository source: repository metadata credentials are unavailable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			th := newTerraformHub(t)
			if tc.google {
				th.connectGoogle(t)
			}
			if tc.noRepositoryCredentials {
				links, err := th.store.GithubLinks(t.Context())
				if err != nil || len(links) != 1 {
					t.Fatalf("GitHub fixture accounts = %v, %v; want one", links, err)
				}
				if err := th.store.DeleteGithub(t.Context(), links[0].ID); err != nil {
					t.Fatal(err)
				}
			}
			var project int64
			if tc.project {
				project = th.project
			}
			th.topic(t, "top_refused", project, tc.checkout)
			got := th.refused(t, "top_refused", http.StatusUnprocessableEntity)
			if got != tc.want {
				t.Fatalf("refusal = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNodeVaultTerraformHidesAnotherNodesTopic(t *testing.T) {
	t.Parallel()
	th := newTerraformHub(t)
	th.connectGoogle(t)
	th.topic(t, "top_sandbox", th.project, terraformCheckout)
	other := th.online("other node", nothing())
	got := requestTerraform(t, th.hub.reports(other.record.ID), th.client, "top_sandbox", http.StatusNotFound)
	if strings.Contains(string(got), "files") {
		t.Fatalf("another node's request received files: %s", got)
	}
	requestTerraform(t, th.reports, th.client, "top_missing", http.StatusNotFound)
}
