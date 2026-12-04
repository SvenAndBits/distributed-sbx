//go:build sandboxvm

package smoke

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func stepRelayTrust(t *testing.T, s *smoke) {
	proveRelayTrust(t, s, true)
}

func proveRelayTrust(t *testing.T, s *smoke, intercepted bool) {
	t.Helper()
	if intercepted {
		s.must(t, "test -f "+vm.GuestInterceptionCA)
	} else {
		s.must(t, "test ! -e "+vm.GuestInterceptionCA)
	}
	// One hub-owned root survives every boot and leaf replacement in this walk.
	if s.relayCA == nil {
		ca, err := relayca.New("relay.example", "guest", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		s.relayCA = ca
	}
	ca := s.relayCA
	leaf, err := ca.Issue("t0123456789abcdef", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	guest := s.sandbox(t)
	if err := vm.InstallRelayTrust(s.ctx, vm.NewShell(guest), string(ca.CertificatePEM)); err != nil {
		t.Fatal(err)
	}
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})
	if err := guest.FS().Write(s.ctx, "/run/distributed/relay-test-leaf.pem", certificate); err != nil {
		t.Fatal(err)
	}
	output, status := s.sh(t, "openssl verify -CAfile "+vm.RelayCABundle+" /run/distributed/relay-test-leaf.pem")
	if status != 0 || !strings.Contains(output, ": OK") {
		t.Fatalf("rebuilt guest trust: exit %d %s", status, output)
	}
	if intercepted {
		s.must(t, "openssl verify -CAfile "+vm.RelayCABundle+" "+vm.GuestInterceptionCA)
	} else {
		s.must(t, "test ! -e "+vm.GuestInterceptionCA)
	}
	// A real guest process reaches the same two-label URL over both loopback
	// families, trusting the installed root even on a boot without interception.
	s.must(t, "mkdir -p /tmp/relay-proof/cgi-bin && printf 'guest-relay-ok' > /tmp/relay-proof/index.html && busybox-extras httpd -p 3000 -h /tmp/relay-proof && busybox-extras httpd -p 4000 -h /tmp/relay-proof")
	for path, script := range map[string]string{
		"/tmp/relay-proof/cgi-bin/login":   "#!/bin/sh\nprintf 'Status: 302 Found\\r\\nLocation: https://auth.t0123456789abcdef.relay.example:31000/cgi-bin/session\\r\\nSet-Cookie: application=ok; Domain=t0123456789abcdef.relay.example; Path=/; Secure\\r\\n\\r\\n'\n",
		"/tmp/relay-proof/cgi-bin/session": "#!/bin/sh\nprintf 'Content-Type: text/plain\\r\\n\\r\\n%s' \"$HTTP_COOKIE\"\n",
	} {
		if err := guest.FS().Write(s.ctx, path, []byte(script)); err != nil {
			t.Fatal(err)
		}
	}
	s.must(t, "chmod +x /tmp/relay-proof/cgi-bin/login /tmp/relay-proof/cgi-bin/session")
	shell := vm.NewShell(guest)
	var lastConfig vm.RelayProxyConfig
	for range 2 {
		config := vm.RelayProxyConfig{
			TopicID: smokeTopic,
			Relay:   protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"},
			Leases:  []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}, {Key: "auth", Subdomain: "auth", Port: 4000}},
			TLS:     smokeRelayTLS(t, ca),
		}
		lastConfig = config
		status, err := vm.ArmGuestRelay(s.ctx, shell, config)
		if err != nil || !status.Up || status.Port != 31000 {
			t.Fatalf("arm guest relay: %+v, %v", status, err)
		}
		for _, family := range []string{"-4", "-6"} {
			body, exit := s.sh(t, "SSL_CERT_FILE="+vm.RelayCABundle+" curl "+family+" --fail --silent --show-error --max-time 10 https://app.t0123456789abcdef.relay.example:31000/")
			if exit != 0 || strings.TrimSpace(body) != "guest-relay-ok" {
				t.Fatalf("guest HTTPS %s: exit %d: %s", family, exit, body)
			}
		}
		trustEnv := "SSL_CERT_FILE=" + vm.RelayCABundle + " REQUESTS_CA_BUNDLE=" + vm.RelayCABundle + " CURL_CA_BUNDLE=" + vm.RelayCABundle + " NODE_EXTRA_CA_CERTS=" + vm.RelayCABundle + " "
		for _, client := range []string{
			`python3 -c 'import requests; r=requests.get("https://app.t0123456789abcdef.relay.example:31000/", timeout=10); r.raise_for_status(); print(r.text)'`,
			`node -e 'require("https").get("https://app.t0123456789abcdef.relay.example:31000/", r => { if(r.statusCode !== 200) process.exit(1); r.pipe(process.stdout) }).on("error", e => { console.error(e); process.exit(1) })'`,
		} {
			body, exit := s.sh(t, trustEnv+client)
			if exit != 0 || strings.TrimSpace(body) != "guest-relay-ok" {
				t.Fatalf("guest client trust: exit %d: %s", exit, body)
			}
		}
		s.must(t, ": > /tmp/relay-cookie")
		body, exit := s.sh(t, trustEnv+"curl --location --cookie-jar /tmp/relay-cookie --cookie /tmp/relay-cookie --fail --silent --show-error --max-time 10 https://app.t0123456789abcdef.relay.example:31000/cgi-bin/login")
		if exit != 0 || strings.TrimSpace(body) != "application=ok" {
			t.Fatalf("sibling redirect cookie: exit %d: %s", exit, body)
		}
	}
	plain := lastConfig
	plain.Relay = protocol.RelayAuthority{Authority: "relay.localhost:31001", Scheme: "http"}
	plain.TLS = nil
	if _, err := vm.ArmGuestRelay(s.ctx, shell, plain); err != nil {
		t.Fatal(err)
	}
	body, exit := s.sh(t, "curl -6 --fail --silent --show-error --max-time 10 http://app.t0123456789abcdef.relay.localhost:31001/")
	if exit != 0 || strings.TrimSpace(body) != "guest-relay-ok" {
		t.Fatalf("guest plaintext relay: exit %d: %s", exit, body)
	}
	if _, err := vm.ArmGuestRelay(s.ctx, shell, lastConfig); err != nil {
		t.Fatal(err)
	}
	hosts, err := guest.FS().Read(s.ctx, "/etc/hosts")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hosts), "relay.localhost") || !strings.Contains(string(hosts), "app.t0123456789abcdef.relay.example") {
		t.Fatalf("stale hosts after relay replacement: %s", hosts)
	}
	output, exit = s.sh(t, vm.LayerBinary+" stats")
	if exit != 0 {
		t.Fatalf("guest listener inventory: exit %d: %s", exit, output)
	}
	var snapshot stats.Snapshot
	if err := json.Unmarshal([]byte(output), &snapshot); err != nil {
		t.Fatal(err)
	}
	applicationVisible := false
	for _, port := range snapshot.Ports {
		if port.Port == 31000 {
			t.Fatal("internal guest proxy appeared among application listeners")
		}
		if port.Port == 3000 {
			applicationVisible = true
		}
	}
	if !applicationVisible {
		t.Fatal("application listener disappeared from guest stats")
	}
}

func smokeRelayTLS(t *testing.T, ca *relayca.Authority) *protocol.RelayGuestTLS {
	t.Helper()
	leaf, err := ca.Issue("t0123456789abcdef", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return &protocol.RelayGuestTLS{CA: string(ca.CertificatePEM), Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})), PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})), ExpiresAt: leaf.Leaf.NotAfter.Format(time.RFC3339Nano)}
}

func stepRelayRearm(t *testing.T, s *smoke) {
	shell := vm.NewShell(s.sandbox(t))
	_, stderr, exit, err := shell.RunAsRoot(s.ctx, vm.LayerBinary+" relay-proxy stop", "/", nil)
	if err != nil || exit != 0 {
		t.Fatalf("stop guest proxy: %v, exit %d: %s", err, exit, stderr)
	}
	before := guestRelayApplicationPID(t, s)
	reports := make(chan protocol.LifecycleProgressReport, 8)
	custody := &node.AcceptanceStore{Dir: filepath.Join(s.root.TempDir(), "relay-custody")}
	// The fixture booted through the real manager directly; retain that completed
	// boot identity before exercising production node maintenance custody.
	if err := custody.Accept(smokeTopic, node.Acceptance{OperationID: "op_smoke_boot", Kind: "prepare", Generation: 1, Daemon: "original-node"}); err != nil {
		t.Fatal(err)
	}
	if err := custody.Complete(smokeTopic, node.LastApplied{OperationID: "op_smoke_boot", Generation: 1, Outcome: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	s.restarted.UseLifecycleCustody(custody, func(report protocol.LifecycleProgressReport) { reports <- report })
	command := protocol.LifecycleCommand{Project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "owner/smoke"}, TopicID: smokeTopic, OperationID: "op_relay_reconnect", Kind: protocol.OperationRearmRelay, Generation: 1, Revision: 1, Repo: "owner/smoke", Dir: s.checkout, Relay: &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}, {Key: "auth", Subdomain: "auth", Port: 4000}}, RelayTLS: smokeRelayTLS(t, s.relayCA)}
	run := func(command protocol.LifecycleCommand) protocol.LifecycleProgressReport {
		t.Helper()
		ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
		defer cancel()
		if err := s.restarted.AcceptLifecycleCommand(command); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case report := <-reports:
				if report.OperationID != command.OperationID {
					t.Fatalf("report escaped operation fence: %+v", report)
				}
				if report.Status != protocol.OperationRunning {
					return report
				}
			}
		}
	}
	report := run(command)
	if report.Status != protocol.OperationSucceeded || report.RelayProxy == nil || !report.RelayProxy.Up || report.RelayLeafExpiresAt != command.RelayTLS.ExpiresAt {
		t.Fatalf("reconnect re-arm: %+v", report)
	}
	conflict := command
	conflict.OperationID, conflict.Revision = "op_relay_conflict", 2
	conflict.Relay = &protocol.RelayAuthority{Authority: "relay.example:3000", Scheme: "https"}
	conflict.RelayLeases = []protocol.RelayLeaseBoot{{Key: "auth", Subdomain: "auth", Port: 4000}}
	report = run(conflict)
	if report.Status != protocol.OperationFailed || report.Retained != protocol.LifecycleReady || report.RelayProxy == nil || report.RelayProxy.Up || !strings.Contains(report.RelayProxy.Error, "relay_proxy_port_conflict") {
		t.Fatalf("conflicting re-arm: %+v", report)
	}
	if after := guestRelayApplicationPID(t, s); before != after {
		t.Fatalf("failed re-arm replaced application: before=%d after=%d", before, after)
	}
	command.OperationID, command.Revision = "op_relay_recover", 3
	command.RelayTLS = smokeRelayTLS(t, s.relayCA)
	report = run(command)
	if report.Status != protocol.OperationSucceeded || report.RelayProxy == nil || !report.RelayProxy.Up {
		t.Fatalf("recover after conflict: %+v", report)
	}
	after := guestRelayApplicationPID(t, s)
	if before != after {
		t.Fatalf("re-arm replaced the application: before=%d after=%d", before, after)
	}
	body, exit := s.sh(t, "curl --fail --silent --show-error --max-time 10 https://app.t0123456789abcdef.relay.example:31000/")
	if exit != 0 || strings.TrimSpace(body) != "guest-relay-ok" {
		t.Fatalf("recovered proxy: exit %d: %s", exit, body)
	}
}

func guestRelayApplicationPID(t *testing.T, s *smoke) int {
	t.Helper()
	output, exit := s.sh(t, vm.LayerBinary+" stats")
	if exit != 0 {
		t.Fatalf("read guest application identity: exit %d: %s", exit, output)
	}
	var snapshot stats.Snapshot
	if err := json.Unmarshal([]byte(output), &snapshot); err != nil {
		t.Fatal(err)
	}
	for _, port := range snapshot.Ports {
		if port.Port == 3000 {
			return port.PID
		}
	}
	t.Fatal("application has no listener on port 3000")
	return 0
}
