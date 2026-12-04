package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

func TestStartupConfigurationMismatchKeepsTheAcceptedHubOperational(t *testing.T) {
	db := hubdArgs(t, storetest.New(t))
	first := start(t, db, "--relay-host", "relay.example:31000")
	password := first.password
	first.shutDown()
	second := start(t, db, "--relay-host", "other.example:32000", "--origins", "https://different.example", "--public-url", "https://other-hub.example")
	if !strings.Contains(second.said, "3 desired changes pending") {
		t.Fatalf("no startup mismatch: %s", second.said)
	}
	token, code := second.logIn(password)
	if code != http.StatusOK {
		t.Fatalf("accepted browser origin lost access: %d", code)
	}
	var overview api.Overview
	if code := second.get("/api/overview", token, &overview); code != http.StatusOK {
		t.Fatalf("overview: %d", code)
	}
	status := overview.Configuration
	if status == nil || len(status.Differences) != 3 || status.Accepted["DISTRIBUTED_RELAY_HOST"] != "relay.example:31000" || status.Desired["DISTRIBUTED_RELAY_HOST"] != "other.example:32000" {
		t.Fatalf("mismatch not exposed: %+v", status)
	}
	if code := second.get("/api/overview", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated configuration disclosure: %d", code)
	}
	second.shutDown()
	third := start(t, db, "--relay-host", "relay.example:31000")
	token, code = third.logIn(password)
	if code != http.StatusOK {
		t.Fatalf("restored login: %d", code)
	}
	if third.get("/api/overview", token, &overview) != http.StatusOK || len(overview.Configuration.Differences) != 0 {
		t.Fatalf("restoration did not clear mismatch: %+v", overview.Configuration)
	}
}

func TestConfigurationCanonicalizesUnorderedSettings(t *testing.T) {
	a := options{origins: []string{"https://b.example", "https://a.example", "https://a.example"}, registryOrigins: []string{"one.example=https://old.example", "two.example=https://two.example", "one.example=https://one.example"}}
	b := options{origins: []string{"https://a.example", "https://b.example"}, registryOrigins: []string{"one.example=https://one.example", "two.example=https://two.example"}}
	one, err := a.configuration()
	if err != nil {
		t.Fatal(err)
	}
	two, err := b.configuration()
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range one {
		if value != two[key] {
			t.Fatalf("%s differs: %q %q", key, value, two[key])
		}
	}
}

func TestConfigurationRefusesSecretsBeforePersistence(t *testing.T) {
	for _, value := range []string{"https://user:secret@example.com", "https://example.com?token=secret", "https://example.com#secret", "https://example.com/%zz?token=secret"} {
		if _, err := (options{githubAPI: value}).configuration(); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe metadata handling: %v", err)
		}
	}
}

func TestConfigurationDoesNotRecordMalformedSecretBearingDesiredURLs(t *testing.T) {
	db := storetest.New(t)
	first := start(t, hubdArgs(t, db))
	first.shutDown()
	for _, flag := range []string{"--github-api", "--registry-origin"} {
		err := run(t.Context(), append([]string{"serve", flag, "https://example.com/%zz?token=secret"}, hubdArgs(t, db)...), io.Discard, io.Discard)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe desired %s: %v", flag, err)
		}
	}
	status, err := db.Open(t).Configuration(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Differences) != 0 {
		t.Fatalf("unsafe desired URL was persisted: %+v", status.Differences)
	}
}
