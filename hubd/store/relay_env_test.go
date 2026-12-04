package store

import (
	"maps"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestGuestRelayEnvironmentFollowsSuccessfulBoot(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	const topic = "tpc_0123456789abcdef"
	created := createSandboxTopic(t, s, topic)
	leases := []protocol.RelayLeaseDeclaration{{Key: "web", Subdomain: "app", Port: 3000, Env: []string{"PUBLIC_URL", "APP_URL"}}}
	_, err := pinTestRelay(t, s, topic, created.Op.ID, &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, leases)
	if err != nil {
		t.Fatal(err)
	}
	if env, err := s.GuestRelayEnv(ctx, topic); err != nil || len(env) != 0 {
		t.Fatalf("unarmed boot: %v, %v", env, err)
	}
	ready, err := s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: created.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, RelayLeafExpiresAt: "2026-12-01T00:00:00Z"}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PUBLIC_URL":          "https://app.t0123456789abcdef.relay.example:31000",
		"APP_URL":             "https://app.t0123456789abcdef.relay.example:31000",
		"SSL_CERT_FILE":       protocol.RelayCABundlePath,
		"REQUESTS_CA_BUNDLE":  protocol.RelayCABundlePath,
		"CURL_CA_BUNDLE":      protocol.RelayCABundlePath,
		"NODE_EXTRA_CA_CERTS": protocol.RelayCABundlePath,
	}
	if env, err := s.GuestRelayEnv(ctx, topic); err != nil || !maps.Equal(env, want) {
		t.Fatalf("armed boot: %v, %v", env, err)
	}
	next, err := s.IntendLifecycle(ctx, topic, lifecycle.KindRestart, "op_restart", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pinTestRelay(t, s, topic, next.Op.ID, &protocol.RelayAuthority{Authority: "relay.localhost:32000", Scheme: "http"}, leases)
	if err != nil {
		t.Fatal(err)
	}
	if env, err := s.GuestRelayEnv(ctx, topic); err != nil || !maps.Equal(env, want) {
		t.Fatalf("pending boot changed environment: %v, %v", env, err)
	}
	ready, err = s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: next.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, RelayProxy: &protocol.RelayProxyStatus{Up: true, Port: 32000}}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	want["PUBLIC_URL"] = "http://app.t0123456789abcdef.relay.localhost:32000"
	want["APP_URL"] = want["PUBLIC_URL"]
	if env, err := s.GuestRelayEnv(ctx, topic); err != nil || !maps.Equal(env, want) {
		t.Fatalf("replacement boot: %v, %v", env, err)
	}
	next, err = s.IntendLifecycle(ctx, topic, lifecycle.KindRestart, "op_disable", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pinTestRelay(t, s, topic, next.Op.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	ready, err = s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: next.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil || ready.RelayProxy != nil {
		t.Fatalf("relay-off boot retained proxy status: %+v, %v", ready, err)
	}
	if env, err := s.GuestRelayEnv(ctx, topic); err != nil || len(env) != 0 {
		t.Fatalf("relay-off boot retained environment: %v, %v", env, err)
	}
}
