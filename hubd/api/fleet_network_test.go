package api_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestFleetNetworkRestartMarkerTracksBootRulesNotConfigurationGeneration(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	owner := h.online("Fleet executor", &machine{})
	h.sandboxedTopicOn(owner.record.ID, "sandbox", "sandbox")
	ctx := t.Context()
	private, _, _ := newSigningKey(t)
	_, hostKey, _ := newSigningKey(t)
	inventory, err := h.store.ImportFleetCredential(ctx, 0, "Fleet", []byte(private), nil)
	if err != nil {
		t.Fatal(err)
	}
	settings := store.FleetMachineSettings{Name: "target", Endpoint: "127.0.0.1", Port: 22, Account: "deploy", CredentialID: inventory.Credentials[0].ID, HostKey: hostKey, NodeIDs: []string{owner.record.ID}}
	inventory, err = h.store.SaveFleetMachine(ctx, inventory.Revision, "", settings)
	if err != nil {
		t.Fatal(err)
	}
	machineID := inventory.Machines[0].ID
	read := func(topic string, want bool) {
		t.Helper()
		var panel api.TopicDenialsResponse
		h.call(http.MethodGet, "/api/topics/"+topic+"/denials", nil, http.StatusOK, &panel)
		if panel.ChangesPending != want {
			t.Fatalf("%s marker=%v want=%v panel=%+v", topic, panel.ChangesPending, want, panel)
		}
	}
	read("sandbox", true) // No boot snapshot is unproven, not empty grants.
	server := h.reports(owner.record.ID)
	report := protocol.TopicNetworkApplied{TopicID: "sandbox", EnvironmentGeneration: 1, Generation: 0, AppliedAt: time.Now().UTC(), Allow: []string{"vault.example.test:443"}, FleetAllow: []string{}}
	if status := postNetworkApplied(t, server, report); status != http.StatusNoContent {
		t.Fatalf("boot report status=%d", status)
	}
	read("sandbox", false)
	inventory, err = h.store.SetTopicFleetShare(ctx, inventory.Revision, "sandbox", machineID, store.FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	read("sandbox", true)
	// No live rule mutation: the marker persists until a newer physical boot fact.
	state, found, err := h.store.Lifecycle(ctx, "sandbox")
	if err != nil || !found {
		t.Fatalf("lifecycle: %v %v", found, err)
	}
	if _, err := h.store.IntendLifecycle(ctx, "sandbox", lifecycle.KindRestart, "explicit-restart", state.Revision); err != nil {
		t.Fatal(err)
	}
	read("sandbox", true)
	report.AppliedAt = report.AppliedAt.Add(time.Minute)
	report.FleetAllow = []string{"127.0.0.1:22"}
	if status := postNetworkApplied(t, server, report); status != http.StatusNoContent {
		t.Fatalf("restart report=%d", status)
	}
	read("sandbox", false)
	stored, found, err := h.store.TopicNetworkApplied(ctx, "sandbox")
	if err != nil || !found || !slices.Equal(stored.Allow, report.Allow) {
		t.Fatalf("Fleet lost unrelated rules: %+v %v", stored, err)
	}
	if err := h.store.RecordTopicDenials(ctx, "sandbox", []protocol.DeniedHost{{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "127.0.0.1", Port: "22", Count: 1, LastSeen: report.AppliedAt}}, nil); err != nil {
		t.Fatal(err)
	}
	var panel api.TopicDenialsResponse
	h.call(http.MethodGet, "/api/topics/sandbox/denials", nil, http.StatusOK, &panel)
	if len(panel.Denials) != 1 || panel.Denials[0].State != "rule-active" || panel.Denials[0].Allow != "" {
		t.Fatalf("Fleet IP denial classification changed vault actions: %+v", panel)
	}
	settings.Endpoint, settings.Port = "2001:db8::1", 2222
	inventory, err = h.store.SaveFleetMachine(ctx, inventory.Revision, machineID, settings)
	if err != nil {
		t.Fatal(err)
	}
	read("sandbox", true)
	report.AppliedAt = report.AppliedAt.Add(time.Minute)
	report.FleetAllow = []string{"[2001:db8::1]:2222"}
	if status := postNetworkApplied(t, server, report); status != http.StatusNoContent {
		t.Fatalf("IPv6 report=%d", status)
	}
	read("sandbox", false)
	if _, err := h.store.SetTopicFleetShare(ctx, inventory.Revision, "sandbox", machineID, store.FleetDeny); err != nil {
		t.Fatal(err)
	}
	read("sandbox", true) // Removal changes boot-applied rules too.
	report.AppliedAt = report.AppliedAt.Add(time.Minute)
	report.FleetAllow = []string{}
	if status := postNetworkApplied(t, server, report); status != http.StatusNoContent {
		t.Fatalf("removed rule report=%d", status)
	}
	read("sandbox", false)
	report.AppliedAt = report.AppliedAt.Add(time.Minute)
	report.FleetAllow = nil
	if status := postNetworkApplied(t, server, report); status != http.StatusNoContent {
		t.Fatalf("unknown report=%d", status)
	}
	read("sandbox", true)
}

func TestFleetNetworkReportsDropOldNodeInstancesAndInvalidDestinations(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	owner := h.online("owner", &machine{})
	h.sandboxedTopicOn(owner.record.ID, "sandbox", "sandbox")
	server := h.reports(owner.record.ID)
	report := protocol.TopicNetworkApplied{TopicID: "sandbox", EnvironmentGeneration: 1, AppliedAt: time.Now().UTC(), Allow: []string{}, FleetAllow: []string{"10.0.0.0/8:22"}}
	if status := postNetworkApplied(t, server, report); status != http.StatusBadRequest {
		t.Fatalf("invalid rule report=%d", status)
	}
	report.FleetAllow = []string{"127.0.0.1:22"}
	h.fleet.put(owner.record.ID, nodes.Connected{Record: owner.record, BaseURL: owner.server.URL, Token: owner.token, InstanceID: "replacement"})
	if status := postNetworkApplied(t, server, report); status != http.StatusNoContent {
		t.Fatalf("stale instance report=%d", status)
	}
	if _, found, err := h.store.TopicNetworkApplied(t.Context(), "sandbox"); err != nil || found {
		t.Fatalf("stale instance recorded facts: %v %v", found, err)
	}
}
