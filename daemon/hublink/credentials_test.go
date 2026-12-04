package hublink_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
)

// The credential file is the node's identity: the enrollment token that minted
// it is spent, so a daemon that rewrites one it did not understand costs the
// operator a node and a token at once. Both of these are about that.

func TestCredentialsFromANewerDaemonAreRefusedRatherThanRewritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	written := `{"version": 99, "hub": "ws://hub/enroll", "nodeId": "nod_1", "credential": "ndc_1"}`
	if err := os.WriteFile(path, []byte(written), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	if _, err := hublink.LoadCredentials(path); err == nil {
		t.Fatal("LoadCredentials on a newer file succeeded, want an error")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credentials: %v", err)
	}
	if string(raw) != written {
		t.Errorf("credentials were rewritten:\n%s", raw)
	}
}

func TestCredentialsFromBeforeThereWereVersionsAreStillRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	written := `{"hub": "ws://hub/enroll", "nodeId": "nod_1", "credential": "ndc_1"}`
	if err := os.WriteFile(path, []byte(written), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	loaded, err := hublink.LoadCredentials(path)
	if err != nil {
		t.Fatalf("LoadCredentials: %v", err)
	}
	if loaded.NodeID != "nod_1" || loaded.Credential != "ndc_1" {
		t.Errorf("loaded = %+v", loaded)
	}
}

// Saving stamps the version whatever the caller passed, because the shape on
// disk is decided by the code doing the writing and by nothing else.
func TestSavedCredentialsCarryTheVersionThatWroteThem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	if err := hublink.SaveCredentials(path, hublink.Credentials{
		Hub:        "ws://hub/enroll",
		NodeID:     "nod_1",
		Credential: "ndc_1",
	}); err != nil {
		t.Fatalf("SaveCredentials: %v", err)
	}

	loaded, err := hublink.LoadCredentials(path)
	if err != nil {
		t.Fatalf("LoadCredentials: %v", err)
	}
	if loaded.Version != hublink.CredentialsVersion {
		t.Errorf("version = %d, want %d", loaded.Version, hublink.CredentialsVersion)
	}
}
