package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// nodeAPI is the guest-facing vault listener's registry route, on a real
// loopback HTTP server: the helper is the client half of that contract, so what
// it sends and what it does with each answer is what these tests read.
type nodeAPI struct {
	server    *httptest.Server
	asked     atomic.Value // the last host the helper named
	status    atomic.Int32
	expiresIn atomic.Int64
}

func newNodeAPI(t *testing.T) *nodeAPI {
	t.Helper()
	api := &nodeAPI{}
	api.status.Store(http.StatusOK)
	api.expiresIn.Store(int64(time.Hour))
	api.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/vault/registry-token" {
			t.Errorf("helper asked %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer private-vault-bearer" {
			t.Error("helper did not present the topic vault bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var asked struct {
			Host string `json:"host"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Error("helper sent an undecodable request")
		}
		api.asked.Store(asked.Host)
		if status := int(api.status.Load()); status != http.StatusOK {
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(map[string]string{"error": "private-node-detail"}); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(gcp.Token{
			AccessToken: "minted-registry-token",
			ExpiresAt:   time.Now().Add(time.Duration(api.expiresIn.Load())),
		}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(api.server.Close)
	t.Setenv("DISTRIBUTED_ENDPOINT", api.server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	return api
}

func helper(t *testing.T, stdin string, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, strings.NewReader(stdin), &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

// What Docker asks for and what an approval is spelled as are two spellings of
// one authority, and the answer is the JSON document the CLI parses.
func TestGetAnswersAnApprovedHostWithAMintedToken(t *testing.T) {
	api := newNodeAPI(t)

	for _, asked := range []string{"europe-docker.pkg.dev", "https://index.docker.io/v1/\n"} {
		stdout, stderr, code := helper(t, asked, "get")
		if code != 0 || stderr != "" {
			t.Fatalf("get %q = %d, stderr %q", asked, code, stderr)
		}
		var credential struct{ ServerURL, Username, Secret string }
		if err := json.Unmarshal([]byte(stdout), &credential); err != nil {
			t.Fatalf("get %q wrote %q", asked, stdout)
		}
		if credential.ServerURL != strings.TrimSpace(asked) ||
			credential.Username != "oauth2accesstoken" || credential.Secret != "minted-registry-token" {
			t.Fatalf("credential = %+v", credential)
		}
	}
	if got := api.asked.Load(); got != "docker.io" {
		t.Fatalf("node was asked about %v, want the canonical Docker Hub authority", got)
	}
}

// The one answer the CLI reads as "try your next credential source". Anything
// else fails the pull, so a host with no approval, a host no approval could
// name, and a node that refuses must all produce exactly this sentence.
func TestGetReportsNoCredentialWhereThereIsNoApproval(t *testing.T) {
	api := newNodeAPI(t)

	for _, refused := range []int{http.StatusForbidden, http.StatusNotFound} {
		api.status.Store(int32(refused))
		stdout, _, code := helper(t, "europe-docker.pkg.dev", "get")
		if code == 0 || strings.TrimSpace(stdout) != "credentials not found in native keychain" {
			t.Fatalf("node %d answered %q with code %d", refused, stdout, code)
		}
	}
	api.status.Store(http.StatusOK)
	for _, unmappable := range []string{"", "127.0.0.1:5000", ".pkg.dev", "ftp://registry.example.com"} {
		stdout, _, code := helper(t, unmappable, "get")
		if code == 0 || strings.TrimSpace(stdout) != "credentials not found in native keychain" {
			t.Fatalf("%q answered %q with code %d", unmappable, stdout, code)
		}
	}
}

// A node that is there but failing is not a host without a credential: saying
// "not found" there would hide a broken topic behind an anonymous pull. The
// helper fails instead, and never reprints what the node said.
func TestGetFailsLoudlyAndQuietlyOnANodeThatIsNotAnswering(t *testing.T) {
	api := newNodeAPI(t)

	api.status.Store(http.StatusServiceUnavailable)
	stdout, _, code := helper(t, "europe-docker.pkg.dev", "get")
	if code == 0 || strings.Contains(stdout, "credentials not found") || strings.Contains(stdout, "private-node-detail") {
		t.Fatalf("unavailable node answered %q with code %d", stdout, code)
	}

	// An expired token is a node contract violation, not a credential.
	api.status.Store(http.StatusOK)
	api.expiresIn.Store(int64(-time.Minute))
	if stdout, _, code = helper(t, "europe-docker.pkg.dev", "get"); code == 0 || strings.Contains(stdout, "credentials not found") {
		t.Fatalf("expired token answered %q with code %d", stdout, code)
	}

	// Outside a guest there is no node to ask, and no host is "not found".
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "")
	if stdout, _, code = helper(t, "europe-docker.pkg.dev", "get"); code == 0 || strings.Contains(stdout, "credentials not found") {
		t.Fatalf("unconfigured helper answered %q with code %d", stdout, code)
	}
}

// The rest of the protocol. Nothing is stored, so storing and erasing succeed
// without doing anything and listing is empty — and neither reaches the node.
func TestStoreEraseAndListNeitherWriteNorAskTheNode(t *testing.T) {
	api := newNodeAPI(t)

	for _, verb := range []string{"store", "erase"} {
		if stdout, stderr, code := helper(t, `{"ServerURL":"europe-docker.pkg.dev","Username":"u","Secret":"s"}`, verb); code != 0 || stdout != "" || stderr != "" {
			t.Fatalf("%s = %d, stdout %q, stderr %q", verb, code, stdout, stderr)
		}
	}
	stdout, stderr, code := helper(t, "", "list")
	if code != 0 || strings.TrimSpace(stdout) != "{}" || stderr != "" {
		t.Fatalf("list = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if got := api.asked.Load(); got != nil {
		t.Fatalf("a non-get verb asked the node about %v", got)
	}

	for _, args := range [][]string{{}, {"get", "extra"}, {"unknown"}} {
		if _, stderr, code := helper(t, "", args...); code == 0 || stderr == "" {
			t.Fatalf("args %v = %d, stderr %q", args, code, stderr)
		}
	}
}
