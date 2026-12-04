package vaultexec

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func TestNodeErrorsAreBoundedAndRedacted(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"unauthorized", 401, `{"error":"private-topic-vault-bearer"}`, "DISTRIBUTED_VAULT_TOKEN"},
		{"revoked", 403, `{"error":"private-google-refresh-token"}`, "approval"},
		{"malformed", 200, `{"accessToken":"private-token","expireTime":"bad"}`, "invalid"},
		{"expired", 200, `{"accessToken":"private-token","expireTime":"2000-01-01T00:00:00Z"}`, "expired"},
		{"oversized", 200, strings.Repeat("x", maxNodeResponse+1), "1 MiB"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(scenario.status)
				if _, err := fmt.Fprint(w, scenario.body); err != nil {
					t.Error(err)
				}
			})
			_, err := client.Token(t.Context(), "pinned-id")
			if err == nil || !strings.Contains(err.Error(), scenario.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("unsafe/unhelpful error: %v", err)
			}
		})
	}
}

func TestNodeRedirectNeverForwardsVaultBearer(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer target.Close()
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	})
	if _, err := client.Profiles(t.Context()); err == nil || redirected.Load() != 0 {
		t.Fatalf("node redirect followed: calls=%d err=%v", redirected.Load(), err)
	}
}

func TestNodeRejectsAmbiguousAndWithdrawnProfiles(t *testing.T) {
	for _, field := range []string{"retired", "build", "missing-id", "invalid-account"} {
		t.Run(field, func(t *testing.T) {
			grant := approvedProfile()
			switch field {
			case "retired":
				grant.Retired = true
			case "build":
				grant.Kind = "build"
			case "missing-id":
				grant.ID = ""
			case "invalid-account":
				grant.GCP.ServiceAccount = "private-untrusted-response"
			}
			client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) { writeProfiles(t, w, grant) })
			if _, err := client.Profiles(t.Context()); err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("invalid grant accepted or echoed: %v", err)
			}
		})
	}
}

func TestClientRejectsUnsafeEnvironment(t *testing.T) {
	for _, endpoint := range []string{"", "file:///node", "http://private:secret@localhost", "http://localhost/?token=private", "http://localhost/#private"} {
		if _, err := NewClient(endpoint, fixtureBearer); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe endpoint accepted or echoed: %v", err)
		}
	}
	if _, err := NewClient("http://127.0.0.1:1234", "private\r\nheader"); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unsafe bearer accepted or echoed: %v", err)
	}
}

func TestDiscoveryRejectsDuplicateNamesAndIDs(t *testing.T) {
	for _, duplicate := range []string{"name", "id"} {
		t.Run(duplicate, func(t *testing.T) {
			first, second := approvedProfile(), approvedProfile()
			if duplicate == "name" {
				second.ID = "another-grant"
			} else {
				second.Name = "another-profile"
			}
			client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) {
				if err := json.NewEncoder(w).Encode(struct {
					Profiles []vault.Grant `json:"profiles"`
				}{[]vault.Grant{first, second}}); err != nil {
					t.Error(err)
				}
			})
			if _, err := client.Profiles(t.Context()); err == nil || !strings.Contains(err.Error(), "ambiguous") {
				t.Fatalf("duplicate %s was not rejected: %v", duplicate, err)
			}
		})
	}
}

func TestNoDefaultProjectOrAmbientGoogleAuthority(t *testing.T) {
	env := commandEnvironment([]string{"HOME=/ordinary/home", "PATH=/ordinary/bin", "GOOGLE_PROJECT=ambient", "CLOUDSDK_CORE_PROJECT=ambient", "CLOUDSDK_AUTH_DISABLE_CREDENTIALS=true", "GOOGLE_BACKEND_ACCESS_TOKEN=private", "GCS_IMPERSONATE_SERVICE_ACCOUNT=ambient"}, "/invocation/adc.json", "/invocation/gcloud", "")
	for _, entry := range env {
		if strings.Contains(entry, "ambient") || strings.Contains(entry, "private") || strings.Contains(entry, "DISABLE_CREDENTIALS") || strings.Contains(entry, "PROJECT=") {
			t.Fatalf("inherited authority survived: %s", entry)
		}
	}
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "HOME=/ordinary/home") || !strings.Contains(joined, "PATH=/ordinary/bin") {
		t.Fatal("ordinary environment changed")
	}
}
