//go:build sandboxvm

package vm

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestBootForwardsConfiguredServiceCertificateTrust(t *testing.T) {
	file := serviceTrustBundle(t)
	t.Setenv("SSL_CERT_FILE", file)
	clone, err := NewCloneSecret("https://forge.example:8443/group/api.git", "private-project-PAT")
	if err != nil {
		t.Fatal(err)
	}
	statics, err := NewStaticSecrets("trust-topic", map[string][]string{"API_KEY": {"api.example"}}, map[string]string{"API_KEY": "private-api-key"})
	if err != nil {
		t.Fatal(err)
	}
	for _, withClone := range []bool{true, false} {
		selectedClone, selectedStatics := clone, []*StaticSecret(nil)
		if !withClone {
			selectedClone, selectedStatics = nil, statics
		}
		opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, selectedClone, nil, selectedStatics, protocol.SandboxLogInfo)
		if err != nil {
			t.Fatal(err)
		}
		var runtime microsandbox.SandboxConfig
		for _, option := range opts {
			option(&runtime)
		}
		if runtime.Network == nil || runtime.Network.TLS == nil {
			t.Fatal("configured upstream trust did not reach the runtime network")
		}
		tls := runtime.Network.TLS
		if !slices.Equal(tls.UpstreamCACerts, []string{file}) || tls.VerifyUpstream == nil || !*tls.VerifyUpstream || len(tls.ScopedVerifyUpstream) != 0 {
			t.Fatalf("runtime upstream trust = %+v", tls)
		}
		for _, value := range runtime.Env {
			if strings.Contains(value, file) || strings.Contains(value, "private-project-PAT") || strings.Contains(value, "private-api-key") {
				t.Fatal("host-only trust or credentials reached the guest environment")
			}
		}
	}
}

func TestBootWithoutConfiguredTrustUsesNativeRoots(t *testing.T) {
	t.Setenv("SSL_CERT_FILE", "")
	clone, err := NewCloneSecret("https://forge.example:8443/group/api.git", "private-project-PAT")
	if err != nil {
		t.Fatal(err)
	}
	tls := bootTLS(t, &sandbox.Config{ResolvedImage: testImage}, clone, nil, protocol.SandboxLogInfo)
	if tls == nil || len(tls.UpstreamCACerts) != 0 || tls.VerifyUpstream == nil || !*tls.VerifyUpstream {
		t.Fatalf("native verified upstream trust was replaced: %+v", tls)
	}
}

func TestBootRejectsInvalidConfiguredCertificateTrust(t *testing.T) {
	malformed := filepath.Join(t.TempDir(), "malformed.pem")
	if err := os.WriteFile(malformed, []byte("not PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	clone, err := NewCloneSecret("https://forge.example/group/api.git", "private-project-PAT")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{malformed, filepath.Join(t.TempDir(), "missing.pem")} {
		t.Run(file, func(t *testing.T) {
			t.Setenv("SSL_CERT_FILE", file)
			if _, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, clone, nil, nil, protocol.SandboxLogInfo); err == nil || !strings.Contains(err.Error(), "SSL_CERT_FILE") {
				t.Fatalf("invalid configured trust did not fail before boot: %v", err)
			}
		})
	}
}
