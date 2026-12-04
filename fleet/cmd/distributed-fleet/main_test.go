package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
)

func TestListCurrentTopic(t *testing.T) {
	listing := fleet.Listing{ConfigPath: "/run/fleet/config-1/ssh_config", Machines: []fleet.Entry{{ID: "machine-1", Name: "Database", Aliases: []string{"db", "production"}, Description: "Primary database", Account: "diagnostics", Target: "fleet-machine-1"}, {ID: "machine-2", Name: "Backup", Aliases: []string{}, Account: "backup", Target: "fleet-machine-2"}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fleet" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer topic-vault-bearer" {
			t.Error("discovery did not use the topic Vault bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err := json.NewEncoder(w).Encode(listing); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "topic-vault-bearer")
	// The topic's Vault bearer is the only credential: no session token exists.
	t.Setenv("DISTRIBUTED_TOKEN", "")
	if err := os.Unsetenv("DISTRIBUTED_TOKEN"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		command := newCommand()
		command.SetContext(t.Context())
		command.SetArgs(args)
		var out bytes.Buffer
		command.SetOut(&out)
		if err := command.Execute(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), listing.ConfigPath) || !strings.Contains(out.String(), "fleet-machine-1") {
			t.Fatalf("missing discovery facts: %s", out.String())
		}
		if len(args) == 2 {
			var got fleet.Listing
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, listing) {
				t.Fatalf("listing JSON lost fields: %+v", got)
			}
		} else {
			for _, text := range []string{"ALIASES", "db, production", "\n  Primary database\n", "Backup"} {
				if !strings.Contains(out.String(), text) {
					t.Fatalf("table missing %q: %s", text, out.String())
				}
			}
		}
	}
}

func TestListUnavailableIsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	if _, err := discover(t.Context(), server.URL, "topic-vault-bearer"); err == nil {
		t.Fatal("unavailable node returned an empty list")
	}
	for _, endpoint := range []string{"", "file:///tmp/node", "http://user:secret@node"} {
		if _, err := discover(t.Context(), endpoint, "token"); err == nil {
			t.Fatal("invalid endpoint accepted")
		}
	}
	if _, err := discover(t.Context(), server.URL, ""); err == nil || !strings.Contains(err.Error(), "DISTRIBUTED_VAULT_TOKEN") {
		t.Fatalf("missing Vault bearer: %v", err)
	}
}

func TestNoAuthenticationManagementVerbs(t *testing.T) {
	for _, verb := range []string{"exec", "grant", "approve"} {
		command := newCommand()
		command.SetArgs([]string{verb})
		if err := command.Execute(); err == nil {
			t.Fatalf("unexpected verb %s", verb)
		}
	}
}
