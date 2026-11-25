package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The systemd-creds seam and the unit drop-in are the crypt-free half of the
// bootstrap and live here; the DEK, the recovery keyslot and the orchestration
// around them are the hub's and are tested there. The real TPM seal and unseal
// need a TPM and are validated on a machine that has one, not in CI.

// TestSealArgsNameTheCredentialAndBindToPresence holds the real systemd-creds
// command to the two decisions the design settled: the credential is named so
// LoadCredentialEncrypted can find it, and nothing binds the seal to PCRs.
func TestSealArgsNameTheCredentialAndBindToPresence(t *testing.T) {
	args := strings.Join(sealArgs(), " ")

	if !strings.Contains(args, "--name=hub-dek") {
		t.Errorf("seal must name the credential hub-dek, got %q", args)
	}
	if strings.Contains(args, "--tpm2-pcrs") {
		t.Errorf("seal must not bind to PCRs, got %q", args)
	}
	if !strings.Contains(args, "--with-key=tpm2") {
		t.Errorf("seal must root in the TPM alone, got %q", args)
	}
}

func TestWriteCredentialDropinPointsTheUnitAtTheSealedKey(t *testing.T) {
	root := t.TempDir()
	host := Host{Root: root, GOOS: "linux"}

	wrapped := "/var/lib/distributed-hubd/hub-dek.cred"
	path, err := host.WriteCredentialDropin(System, wrapped)
	if err != nil {
		t.Fatalf("WriteCredentialDropin: %v", err)
	}

	want := filepath.Join(root, "etc", "systemd", "system", dropinDirName, dropinCredsFile)
	if path != want {
		t.Errorf("drop-in at %q, want %q", path, want)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read drop-in: %v", err)
	}
	line := "LoadCredentialEncrypted=hub-dek:" + wrapped
	if !strings.Contains(string(content), line) {
		t.Errorf("drop-in is %q, want it to carry %q", content, line)
	}
	if !strings.Contains(string(content), "[Service]") {
		t.Errorf("drop-in is %q, want a [Service] section", content)
	}
}
