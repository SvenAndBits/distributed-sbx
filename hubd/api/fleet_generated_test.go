package api_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func TestGenerateFleetCredentialHTTP(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	const path = "/api/fleet/credentials/generate"
	var inv api.FleetInventory
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inv)
	if inv.Revision != 0 || len(inv.Credentials) != 0 {
		t.Fatalf("initial inventory: %+v", inv)
	}
	h.call(http.MethodPost, path, map[string]any{"revision": 0, "label": "generated"}, http.StatusOK, &inv)
	if inv.Revision != 1 || len(inv.Credentials) != 1 || len(inv.Machines) != 0 {
		t.Fatalf("generated inventory: %+v", inv)
	}
	public, err := sshkeys.PublicKey(inv.Credentials[0].PublicKey)
	if err != nil || public.Type() != ssh.KeyAlgoED25519 || inv.Credentials[0].Fingerprint != ssh.FingerprintSHA256(public) {
		t.Fatalf("generated public key: %+v %v", inv.Credentials[0], err)
	}
	encoded, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"PRIVATE KEY", "privateKey", "passphrase"} {
		if strings.Contains(string(encoded), forbidden) || strings.Contains(h.said.String(), forbidden) {
			t.Fatalf("private material in inventory/log: %s", forbidden)
		}
	}
	before := inv
	for _, test := range []struct {
		name     string
		body     json.RawMessage
		status   int
		conflict string
	}{
		{"missing revision", json.RawMessage(`{"label":"missing"}`), 400, ""},
		{"null revision", json.RawMessage(`{"revision":null,"label":"missing"}`), 400, ""},
		{"malformed", json.RawMessage(`{"revision":`), 400, ""},
		{"unknown", json.RawMessage(`{"revision":1,"label":"unknown","privateKey":"secret-sentinel"}`), 400, ""},
		{"wrong type", json.RawMessage(`{"revision":"1","label":"wrong"}`), 400, ""},
		{"array", json.RawMessage(`[]`), 400, ""},
		{"null", json.RawMessage(`null`), 400, ""},
		{"empty label", json.RawMessage(`{"revision":1,"label":""}`), 400, ""},
		{"whitespace label", json.RawMessage(`{"revision":1,"label":"   "}`), 400, ""},
		{"duplicate", json.RawMessage(`{"revision":1,"label":"generated"}`), 409, ""},
		{"stale", json.RawMessage(`{"revision":0,"label":"stale"}`), 409, "revision"},
		{"body limit", json.RawMessage(`{"revision":1,"label":"` + strings.Repeat("x", 64<<10) + `"}`), 413, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var problem struct{ Error, Conflict string }
			// Malformed JSON cannot pass through the JSON-encoding call helper.
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.url+path, strings.NewReader(string(test.body)))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+h.token)
			request.Header.Set("Origin", appOrigin)
			request.Header.Set("Content-Type", "application/json")
			response, err := h.client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != test.status || problem.Conflict != test.conflict || strings.Contains(problem.Error, "secret-sentinel") {
				t.Fatalf("rejected input: status=%d problem=%+v", response.StatusCode, problem)
			}
			h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inv)
			if !reflect.DeepEqual(inv, before) {
				t.Fatalf("failed write changed inventory: %+v", inv)
			}
		})
	}
	h.token = ""
	h.call(http.MethodPost, path, map[string]any{"revision": 1, "label": "unauthorized"}, http.StatusUnauthorized, nil)
	actual, err := h.store.FleetInventory(t.Context())
	if err != nil || actual.Revision != 1 || len(actual.Credentials) != 1 {
		t.Fatalf("unauthorized mutation: %+v %v", actual, err)
	}
	if strings.Contains(h.said.String(), "secret-sentinel") {
		t.Fatal("unknown private input reached logs")
	}
}

func TestGenerateFleetCredentialHTTPUnavailableAndRedactedStorageFailure(t *testing.T) {
	t.Parallel()
	const path = "/api/fleet/credentials/generate"
	without := newHubWithoutDEK(t)
	var before, after api.FleetInventory
	without.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &before)
	if before.Revision != 0 || len(before.Credentials) != 0 {
		t.Fatalf("initial no-DEK inventory: %+v", before)
	}
	without.call(http.MethodPost, path, map[string]any{"revision": 0, "label": "unavailable"}, http.StatusServiceUnavailable, nil)
	without.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &after)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("no-DEK write changed inventory: %+v", after)
	}
	h := newHub(t, "")
	// Authentication retains its live store; only the API's persistence store fails.
	closed := storetest.Open(t, storetest.WithCipher(apiTestCipher(t)))
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	h.api.Store = closed
	var problem struct{ Error string }
	h.call(http.MethodPost, path, map[string]any{"revision": 0, "label": "storage-label-sentinel"}, http.StatusInternalServerError, &problem)
	if problem.Error != "Fleet operation failed" || strings.Contains(h.said.String(), "storage-label-sentinel") || strings.Contains(h.said.String(), "PRIVATE KEY") {
		t.Fatalf("unredacted storage error: %+v", problem)
	}
}
