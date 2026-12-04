package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// A project's denials sum its topics wherever they run, and say per node
// whether that node's current overlay already carries the allow rule. A node
// that is away cannot be asked, and answers the destination as not allowed
// rather than failing the whole request.
func TestProjectDenialsSumTopicsAndReadEachNodesOverlay(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	fileNode := func(allow string, status int) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/sandbox-file") {
				http.NotFound(w, r)
				return
			}
			if status != 0 {
				http.Error(w, "file unavailable", status)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network:\n  allow: [" + allow + "]\n")})
		})
	}
	here := h.online("a machine", fileNode("registry.npmjs.org", 0)).record.ID
	// A second connected node, carrying a different overlay, so a per-node
	// answer cannot be right by having only one node to be right about.
	elsewhere := h.online("another machine", fileNode("something.else.example.com", 0)).record.ID
	// A node that is connected but refuses to say what its overlay holds. It is
	// no more knowable than one that is away, and must not read as either
	// answered or allowed.
	refusing := h.online("a sullen machine", fileNode("", http.StatusInternalServerError)).record.ID
	// A node carrying the suffix rule rather than the exact one: it covers the
	// name, the way the node's firewall reads it.
	suffixed := h.online("a suffixed machine", fileNode(".NPMJS.org", 0)).record.ID
	away := h.enroll("an absent machine").ID
	h.sandboxedTopicOn(here, "top_here", "sandboxed work")
	h.sandboxedTopicOn(elsewhere, "top_elsewhere", "sandboxed work elsewhere")
	h.sandboxedTopicOn(refusing, "top_refusing", "sandboxed work it will not discuss")
	h.sandboxedTopicOn(away, "top_away", "more sandboxed work")
	h.sandboxedTopicOn(suffixed, "top_suffixed", "sandboxed work under a suffix")

	seen := time.Date(2026, time.August, 18, 9, 0, 0, 0, time.UTC)
	npm := protocol.DeniedHost{
		Direction: "egress", Protocol: "tcp", PeerKind: "domain",
		Peer: "registry.npmjs.org", Port: "443",
	}
	npm.Count, npm.LastSeen = 4, seen
	if err := h.store.RecordTopicDenials(t.Context(), "top_here", []protocol.DeniedHost{
		npm,
		{
			Direction: "egress", Protocol: "icmp", PeerKind: "address",
			Peer: "203.0.113.4", Count: 1, LastSeen: seen.Add(-time.Hour),
		},
	}, nil); err != nil {
		t.Fatalf("store denials on the connected node: %v", err)
	}
	npm.Count, npm.LastSeen = 6, seen.Add(time.Minute)
	if err := h.store.RecordTopicDenials(
		t.Context(), "top_away", []protocol.DeniedHost{npm}, nil,
	); err != nil {
		t.Fatalf("store denials on the absent node: %v", err)
	}
	npm.Count, npm.LastSeen = 3, seen.Add(2*time.Minute)
	if err := h.store.RecordTopicDenials(
		t.Context(), "top_elsewhere", []protocol.DeniedHost{npm}, nil,
	); err != nil {
		t.Fatalf("store denials on the second connected node: %v", err)
	}
	npm.Count, npm.LastSeen = 1, seen.Add(-time.Minute)
	if err := h.store.RecordTopicDenials(
		t.Context(), "top_suffixed", []protocol.DeniedHost{npm}, nil,
	); err != nil {
		t.Fatalf("store denials on the suffixed node: %v", err)
	}
	npm.Count, npm.LastSeen = 2, seen.Add(3*time.Minute)
	if err := h.store.RecordTopicDenials(
		t.Context(), "top_refusing", []protocol.DeniedHost{npm}, nil,
	); err != nil {
		t.Fatalf("store denials on the refusing node: %v", err)
	}

	var answer api.ProjectDenialsResponse
	h.call(http.MethodGet, h.projectPath("/api/project-denials/", "acme/payments-api"),
		nil, http.StatusOK, &answer)
	if len(answer.Destinations) != 2 {
		t.Fatalf("destinations = %+v, want two", answer.Destinations)
	}

	summed := answer.Destinations[0]
	if summed.Peer != "registry.npmjs.org" || summed.Packets != 16 || summed.Topics != 5 {
		t.Fatalf("summed = %+v, want 16 packets over all five topics", summed)
	}
	// A known domain is offered its ecosystem's suffix rule and labelled; the
	// exact rule a node already carries still counts as allowing it below.
	if summed.Allow != ".npmjs.org:443" || summed.Reason != "" ||
		!slices.Contains(summed.Known, "Node") {
		t.Fatalf("allow rule = %q (%q) known %v, want Node's suffix rule and label",
			summed.Allow, summed.Reason, summed.Known)
	}
	allowed := map[string]bool{}
	reachable := map[string]bool{}
	topics := map[string]string{}
	for _, node := range summed.Nodes {
		allowed[node.NodeID] = node.Allowed
		reachable[node.NodeID] = node.Reachable
		topics[node.NodeID] = node.TopicID
	}
	if len(summed.Nodes) != 5 || topics[here] != "top_here" || topics[suffixed] != "top_suffixed" ||
		topics[elsewhere] != "top_elsewhere" || topics[refusing] != "top_refusing" ||
		topics[away] != "top_away" {
		t.Fatalf("nodes = %+v, want each node's topic", summed.Nodes)
	}
	if !allowed[here] {
		t.Errorf("the connected node's overlay already carries the rule, but it read as absent")
	}
	if !allowed[suffixed] {
		t.Errorf("a suffix rule covers the name, but the node read as not allowing it")
	}
	// The other connected node answered, and its overlay is somebody else's:
	// each node's answer has to be its own.
	if allowed[elsewhere] || !reachable[elsewhere] {
		t.Errorf("the second node answered without the rule, but read as %v/%v",
			allowed[elsewhere], reachable[elsewhere])
	}
	if allowed[away] || reachable[away] {
		t.Errorf("an unreachable node cannot be known to allow anything")
	}
	// Connected is not answered: a node that refused says nothing, and the
	// request still succeeds.
	if allowed[refusing] || reachable[refusing] {
		t.Errorf("a node that refused read as %v/%v, want neither answered nor allowed",
			allowed[refusing], reachable[refusing])
	}
	if !reachable[here] {
		t.Errorf("the connected node answered, so its entry must not read as unreachable")
	}

	// A destination no rule can be written for carries the refusal instead.
	icmp := answer.Destinations[1]
	if icmp.Allow != "" || icmp.Reason == "" {
		t.Fatalf("ICMP denial = %+v, want no rule and a reason", icmp)
	}

	// A project nobody denied anything to answers an empty list, never null,
	// and something that is not a repository name is refused.
	var quiet api.ProjectDenialsResponse
	h.call(http.MethodGet, h.projectPath("/api/project-denials/", "acme/billing"), nil, http.StatusOK, &quiet)
	if quiet.Destinations == nil || len(quiet.Destinations) != 0 {
		t.Fatalf("quiet project = %+v, want an empty list", quiet.Destinations)
	}
	h.call(http.MethodGet, "/api/project-denials/payments-api", nil, http.StatusBadRequest, nil)
}
