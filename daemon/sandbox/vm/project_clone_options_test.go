//go:build sandboxvm

package vm

import (
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestGitLabHTTPSCustomPortIsInterceptedWithUpstreamVerification(t *testing.T) {
	clone, err := NewCloneSecret("https://forge.example:8443/apps/gitlab/Group/Sub/Api.git", "private-test-PAT")
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []protocol.SandboxLogLevel{protocol.SandboxLogInfo, protocol.SandboxLogTrace} {
		cfg := &sandbox.Config{ResolvedImage: "debian:bookworm"}
		cfg.Network.Allow = []string{"unrelated.example"}
		tls := bootTLS(t, cfg, clone, nil, level)
		if tls == nil || !slices.Equal(tls.InterceptedPorts, []uint16{443, 8443}) || tls.VerifyUpstream == nil || !*tls.VerifyUpstream {
			t.Fatalf("custom-port TLS authority: %+v", tls)
		}
		if slices.Contains(tls.Bypass, "forge.example") {
			t.Fatal("selected GitLab host bypassed credential interception")
		}
	}
}
