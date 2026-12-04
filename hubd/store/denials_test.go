package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestTopicNetworkAppliedRoundTripAndReplacement(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")
	createTopicRow(t, store, Topic{
		ID: "top_network", NodeID: enrollment.Node.ID, Name: "sandboxed work",
	})

	first := protocol.TopicNetworkApplied{
		TopicID: "top_network",

		Generation: 7,
		AppliedAt:  epoch.Add(time.Minute),
		Allow:      []string{"github.com:443", "api.example.com:8443"},
	}
	if err := store.RecordTopicNetworkApplied(ctx, first.TopicID, first); err != nil {
		t.Fatalf("record applied policy: %v", err)
	}
	got, found, err := store.TopicNetworkApplied(ctx, first.TopicID)
	if err != nil || !found {
		t.Fatalf("read applied policy: %+v, %v, found %v", got, err, found)
	}
	want := TopicNetworkApplied{
		Generation: first.Generation,
		AppliedAt:  first.AppliedAt,
		Allow:      first.Allow,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("applied policy = %+v, want exact %+v", got, want)
	}

	replacement := protocol.TopicNetworkApplied{
		TopicID: first.TopicID,

		Generation: 8,
		AppliedAt:  epoch.Add(2 * time.Minute),
		Allow:      []string{},
	}
	if err := store.RecordTopicNetworkApplied(ctx, replacement.TopicID, replacement); err != nil {
		t.Fatalf("replace applied policy: %v", err)
	}
	got, found, err = store.TopicNetworkApplied(ctx, replacement.TopicID)
	if err != nil || !found {
		t.Fatalf("read replacement: %+v, %v, found %v", got, err, found)
	}
	want = TopicNetworkApplied{
		Generation: replacement.Generation,
		AppliedAt:  replacement.AppliedAt,
		Allow:      replacement.Allow,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replacement = %#v, want exact %#v", got, want)
	}
}

func TestTopicNetworkAppliedDoesNotRegress(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")
	const topicID = "top_ordered_network"
	createTopicRow(t, store, Topic{
		ID: topicID, NodeID: enrollment.Node.ID, Name: "sandboxed work",
	})

	initial := protocol.TopicNetworkApplied{
		TopicID: topicID,

		Generation: 7,
		AppliedAt:  epoch.Add(2 * time.Minute),
		Allow:      []string{"initial.example.com:443"},
	}
	if err := store.RecordTopicNetworkApplied(ctx, topicID, initial); err != nil {
		t.Fatalf("record initial applied policy: %v", err)
	}

	tests := []struct {
		name   string
		report protocol.TopicNetworkApplied
		want   TopicNetworkApplied
	}{
		{
			name: "lower generation with later timestamp",
			report: protocol.TopicNetworkApplied{
				TopicID: topicID, Generation: 6, AppliedAt: epoch.Add(3 * time.Minute),
				Allow: []string{"stale-generation.example.com:443"},
			},
			want: TopicNetworkApplied{
				Generation: initial.Generation, AppliedAt: initial.AppliedAt, Allow: initial.Allow,
			},
		},
		{
			name: "equal generation with older timestamp",
			report: protocol.TopicNetworkApplied{
				TopicID: topicID, Generation: 7, AppliedAt: epoch.Add(time.Minute),
				Allow: []string{"stale-application.example.com:443"},
			},
			want: TopicNetworkApplied{
				Generation: initial.Generation, AppliedAt: initial.AppliedAt, Allow: initial.Allow,
			},
		},
		{
			name: "equal generation and timestamp",
			report: protocol.TopicNetworkApplied{
				TopicID: topicID, Generation: 7, AppliedAt: initial.AppliedAt,
				Allow: []string{"conflicting-duplicate.example.com:443"},
			},
			want: TopicNetworkApplied{
				Generation: initial.Generation, AppliedAt: initial.AppliedAt, Allow: initial.Allow,
			},
		},
		{
			name: "equal generation with newer timestamp",
			report: protocol.TopicNetworkApplied{
				TopicID: topicID, Generation: 7, AppliedAt: epoch.Add(3 * time.Minute),
				Allow: []string{"restarted.example.com:443"},
			},
			want: TopicNetworkApplied{
				Generation: 7, AppliedAt: epoch.Add(3 * time.Minute),
				Allow: []string{"restarted.example.com:443"},
			},
		},
		{
			name: "newer generation with older timestamp",
			report: protocol.TopicNetworkApplied{
				TopicID: topicID, Generation: 8, AppliedAt: epoch.Add(time.Minute),
				Allow: []string{"new-policy.example.com:443"},
			},
			want: TopicNetworkApplied{
				Generation: 8, AppliedAt: epoch.Add(time.Minute),
				Allow: []string{"new-policy.example.com:443"},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := store.RecordTopicNetworkApplied(ctx, topicID, test.report); err != nil {
				t.Fatalf("record applied policy: %v", err)
			}
			got, found, err := store.TopicNetworkApplied(ctx, topicID)
			if err != nil || !found {
				t.Fatalf("read applied policy: %+v, %v, found %v", got, err, found)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("applied policy = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestTopicNetworkAppliedPersistsAndCascades(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := freshDatabase(t)
	store := openAt(t, path)
	enrollment := enrol(t, store, "laptop")
	if _, err := store.CreateTopicLifecycle(ctx, Topic{
		ID: "top_applied", NodeID: enrollment.Node.ID, Name: "sandboxed work",
	}, "prepare-applied", ExecutionProfile{}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	ready := makeReady(t, store, "top_applied", "prepare-applied")
	applied := protocol.TopicNetworkApplied{
		TopicID: "top_applied",

		Generation:            11,
		AppliedAt:             epoch.Add(time.Hour),
		Allow:                 []string{"registry.example.com:443"},
		EnvironmentGeneration: ready.Generation,
	}
	if err := store.RecordTopicNetworkApplied(ctx, applied.TopicID, applied); err != nil {
		t.Fatalf("record applied policy: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close before reopen: %v", err)
	}

	store = openAt(t, path)
	got, found, err := store.TopicNetworkApplied(ctx, applied.TopicID)
	if err != nil || !found {
		t.Fatalf("read after reopen: %+v, %v, found %v", got, err, found)
	}
	want := TopicNetworkApplied{
		Generation:            applied.Generation,
		AppliedAt:             applied.AppliedAt,
		Allow:                 applied.Allow,
		EnvironmentGeneration: ready.Generation,
		FleetAppliedAt:        applied.AppliedAt,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after reopen = %+v, want %+v", got, want)
	}

	if _, err := store.ForgetTopic(ctx, applied.TopicID, enrollment.Node.ID); err != nil {
		t.Fatalf("forget topic: %v", err)
	}
	got, found, err = store.TopicNetworkApplied(ctx, applied.TopicID)
	if err != nil || found {
		t.Fatalf("after topic deletion: %+v, %v, found %v", got, err, found)
	}
}

func TestTopicNetworkAppliedMissing(t *testing.T) {
	t.Parallel()

	store, _ := open(t)
	got, found, err := store.TopicNetworkApplied(t.Context(), "top_missing")
	if err != nil || found || !reflect.DeepEqual(got, TopicNetworkApplied{}) {
		t.Fatalf("missing applied policy = %+v, %v, found %v", got, err, found)
	}
}

// A report's running totals fold into the durable aggregate: a fresher total
// from the same daemon run replaces the stored count, a smaller one — the node
// restarted and began counting again — is added on top, and first seen never
// moves while last seen follows the freshest report.
func TestTopicDenialsAggregateAcrossReports(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")
	if _, err := createTestTopic(ctx, store, Topic{
		ID: "top_1", NodeID: enrollment.Node.ID, Name: "sandboxed work",
	}); err != nil {
		t.Fatalf("create topic: %v", err)
	}

	first := epoch.Add(time.Minute)
	if err := store.RecordTopicDenials(ctx, "top_1", []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "203.0.113.4", Port: "443", Hostname: "registry.npmjs.org", Count: 4, LastSeen: first},
		{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "10.1.2.3", Port: "", Count: 1, LastSeen: first},
	}, nil); err != nil {
		t.Fatalf("record: %v", err)
	}

	// The same run reports a fresher running total: replaced, not added.
	later := epoch.Add(2 * time.Minute)
	if err := store.RecordTopicDenials(ctx, "top_1", []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "203.0.113.4", Port: "443", Hostname: "registry.npmjs.org", Count: 9, LastSeen: later},
	}, nil); err != nil {
		t.Fatalf("record again: %v", err)
	}

	// The node restarted and counts from zero again: each new run-total folds
	// by its delta against the last, never re-adding the whole total — the
	// node reports its full running sum on every deny event, so 1, 2, 3 after
	// a run that ended at 9 must read 10, 11, 12, not 10, 12, 15.
	restarted := epoch.Add(3 * time.Minute)
	for _, report := range []struct {
		total int
		want  int
	}{{1, 10}, {2, 11}, {3, 12}} {
		if err := store.RecordTopicDenials(ctx, "top_1", []protocol.DeniedHost{
			{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "203.0.113.4", Port: "443", Hostname: "registry.npmjs.org", Count: report.total, LastSeen: restarted},
		}, nil); err != nil {
			t.Fatalf("record after restart: %v", err)
		}
		folded, err := store.TopicDenials(ctx, "top_1")
		if err != nil {
			t.Fatalf("read after restart fold: %v", err)
		}
		if folded[0].Count != report.want {
			t.Fatalf("after run-total %d: count = %d, want %d",
				report.total, folded[0].Count, report.want)
		}
	}

	// A reordered or duplicated report of a total already folded is a zero
	// delta against the base: nothing is re-added.
	if err := store.RecordTopicDenials(ctx, "top_1", []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "203.0.113.4", Port: "443", Hostname: "registry.npmjs.org", Count: 3, LastSeen: restarted},
	}, nil); err != nil {
		t.Fatalf("record a duplicate: %v", err)
	}

	denials, err := store.TopicDenials(ctx, "top_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(denials) != 2 {
		t.Fatalf("denials = %+v, want two destinations", denials)
	}
	npm := denials[0]
	if npm.Peer != "203.0.113.4" || npm.Port != "443" || npm.Hostname != "registry.npmjs.org" {
		t.Fatalf("freshest first: got %+v", npm)
	}
	if npm.Count != 12 {
		t.Fatalf("count = %d, want the restarted run folded linearly", npm.Count)
	}
	if !npm.FirstSeen.Equal(first) || !npm.LastSeen.Equal(restarted) {
		t.Fatalf("seen = %v..%v, want %v..%v", npm.FirstSeen, npm.LastSeen, first, restarted)
	}
	if npm.Direction != "egress" || npm.Protocol != "tcp" || npm.PeerKind != "address" {
		t.Fatalf("denial evidence = %+v, want it stored whole", npm)
	}
	ip := denials[1]
	if ip.Peer != "10.1.2.3" || ip.Port != "" || ip.Count != 1 {
		t.Fatalf("bare-IP denial = %+v", ip)
	}

	// An empty report changes nothing — it never means "cleared".
	if err := store.RecordTopicDenials(ctx, "top_1", nil, nil); err != nil {
		t.Fatalf("empty report: %v", err)
	}
	kept, err := store.TopicDenials(ctx, "top_1")
	if err != nil || len(kept) != 2 {
		t.Fatalf("after empty report: %v, %+v", err, kept)
	}

	counts, err := store.DeniedTopics(ctx, NetworkSilenceRules{})
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if counts["top_1"] != 2 || len(counts) != 1 {
		t.Fatalf("counts = %v, want top_1: 2 alone", counts)
	}
}

func TestTopicDenialsKeepHostnamesOnOnePeerDistinct(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")
	if _, err := createTestTopic(ctx, store, Topic{
		ID: "top_hosts", NodeID: enrollment.Node.ID, Name: "sandboxed work",
	}); err != nil {
		t.Fatalf("create topic: %v", err)
	}

	if err := store.RecordTopicDenials(ctx, "top_hosts", []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "203.0.113.4", Port: "443", Hostname: "api.example.com", Count: 3},
		{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "203.0.113.4", Port: "443", Hostname: "cdn.example.com", Count: 5},
	}, nil); err != nil {
		t.Fatalf("record: %v", err)
	}

	denials, err := store.TopicDenials(ctx, "top_hosts")
	if err != nil || len(denials) != 2 {
		t.Fatalf("read distinct hostnames: %v, %+v", err, denials)
	}
	if denials[0].Hostname != "api.example.com" || denials[1].Hostname != "cdn.example.com" {
		t.Fatalf("hostnames = %+v, want both observations", denials)
	}
}

func TestTopicDenialSaturationAggregatesAcrossReports(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")
	if _, err := createTestTopic(ctx, store, Topic{
		ID: "top_saturated", NodeID: enrollment.Node.ID, Name: "sandboxed work",
	}); err != nil {
		t.Fatalf("create topic: %v", err)
	}

	first := epoch.Add(time.Minute)
	for _, report := range []protocol.DenialSaturation{
		{Count: 7, LastSeen: first},
		{Count: 11, LastSeen: first.Add(time.Minute)},
		// A smaller running total is a new daemon run and adds whole.
		{Count: 2, LastSeen: first.Add(2 * time.Minute)},
	} {
		if err := store.RecordTopicDenials(ctx, "top_saturated", nil, &report); err != nil {
			t.Fatalf("record saturation %+v: %v", report, err)
		}
	}

	saturation, found, err := store.TopicDenialSaturation(ctx, "top_saturated")
	if err != nil || !found {
		t.Fatalf("read saturation: %+v, %v, found %v", saturation, err, found)
	}
	if saturation.Count != 13 || !saturation.LastSeen.Equal(first.Add(2*time.Minute)) {
		t.Fatalf("saturation = %+v, want 13 at the latest observation", saturation)
	}
}

// A denial without a timestamp is stamped by the hub's clock rather than
// stored as the zero time, and deleting the topic takes its denials with it.
func TestTopicDenialsAreStampedAndCascade(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, at := open(t)
	enrollment := enrol(t, store, "laptop")
	if _, err := store.CreateTopicLifecycle(ctx, Topic{
		ID: "top_gone", NodeID: enrollment.Node.ID, Name: "short-lived",
	}, "prepare-gone", ExecutionProfile{}); err != nil {
		t.Fatalf("create topic: %v", err)
	}

	*at = epoch.Add(time.Hour)
	if err := store.RecordTopicDenials(ctx, "top_gone", []protocol.DeniedHost{
		{Peer: "example.com", Port: "443", Count: 1},
	}, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	denials, err := store.TopicDenials(ctx, "top_gone")
	if err != nil || len(denials) != 1 {
		t.Fatalf("read: %v, %+v", err, denials)
	}
	if !denials[0].LastSeen.Equal(*at) || !denials[0].FirstSeen.Equal(*at) {
		t.Fatalf("stamped %v..%v, want the hub's clock %v",
			denials[0].FirstSeen, denials[0].LastSeen, *at)
	}

	if _, err := store.ForgetTopic(ctx, "top_gone", enrollment.Node.ID); err != nil {
		t.Fatalf("forget: %v", err)
	}
	left, err := store.TopicDenials(ctx, "top_gone")
	if err != nil {
		t.Fatalf("read after forget: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("denials outlived their topic: %+v", left)
	}
}

// A project's denials are the sum of its topics' denials wherever they run:
// one row per destination, and per node the freshest topic that saw it there.
func TestProjectDenialsSumEveryTopicOnEveryNode(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	laptop := enrol(t, store, "laptop").Node.ID
	builder := enrol(t, store, "builder").Node.ID

	for _, topic := range []struct {
		id, node, repo string
	}{
		{"top_old", laptop, "acme/payments-api"},
		{"top_new", laptop, "acme/payments-api"},
		{"top_far", builder, "acme/payments-api"},
		{"top_other", builder, "acme/billing"},
	} {
		if _, err := createTestTopic(ctx, store, Topic{
			ID: topic.id, NodeID: topic.node, Name: topic.id,
			ProjectID: testProject(t, store, topic.repo), Repo: topic.repo,
		}); err != nil {
			t.Fatalf("create topic %s: %v", topic.id, err)
		}
	}

	npm := protocol.DeniedHost{
		Direction: "egress", Protocol: "tcp", PeerKind: "domain",
		Peer: "registry.npmjs.org", Port: "443",
	}
	early := epoch.Add(time.Minute)
	late := epoch.Add(time.Hour)
	for _, report := range []struct {
		topic string
		host  protocol.DeniedHost
	}{
		{"top_old", withCount(npm, 4, early)},
		{"top_new", withCount(npm, 5, late)},
		{"top_far", withCount(npm, 6, epoch.Add(30*time.Minute))},
		// Another project's topic on the same destination, and this project's
		// own second destination: neither may fold into the row above.
		{"top_other", withCount(npm, 99, late)},
		{"top_far", withCount(protocol.DeniedHost{
			Direction: "egress", Protocol: "tcp", PeerKind: "domain",
			Peer: "telemetry.example.com", Port: "443",
		}, 2, epoch.Add(2*time.Hour))},
	} {
		if err := store.RecordTopicDenials(
			ctx, report.topic, []protocol.DeniedHost{report.host}, nil,
		); err != nil {
			t.Fatalf("record for %s: %v", report.topic, err)
		}
	}

	denials, err := store.ProjectDenials(ctx, testProject(t, store, "acme/payments-api"), NetworkSilenceRules{})
	if err != nil {
		t.Fatalf("read project denials: %v", err)
	}
	if len(denials) != 2 {
		t.Fatalf("denials = %+v, want two destinations", denials)
	}
	if denials[0].Peer != "telemetry.example.com" {
		t.Fatalf("freshest first: got %+v", denials[0])
	}

	summed := denials[1]
	if summed.Peer != "registry.npmjs.org" || summed.Port != "443" {
		t.Fatalf("summed destination = %+v", summed)
	}
	if summed.Packets != 15 || summed.Topics != 3 {
		t.Fatalf("summed = %d packets over %d topics, want 15 over 3",
			summed.Packets, summed.Topics)
	}
	if !summed.FirstSeen.Equal(early) || !summed.LastSeen.Equal(late) {
		t.Fatalf("span = %v..%v, want %v..%v",
			summed.FirstSeen, summed.LastSeen, early, late)
	}
	if len(summed.Nodes) != 2 {
		t.Fatalf("nodes = %+v, want both nodes that denied it", summed.Nodes)
	}
	topics := map[string]string{}
	for _, node := range summed.Nodes {
		topics[node.NodeID] = node.TopicID
	}
	if topics[laptop] != "top_new" {
		t.Errorf("laptop topic = %q, want the fresher of its two", topics[laptop])
	}
	if topics[builder] != "top_far" {
		t.Errorf("builder topic = %q, want top_far", topics[builder])
	}

	// A project with no denied topic at all answers an empty list, never null.
	quiet, err := store.ProjectDenials(ctx, testProject(t, store, "acme/nothing"), NetworkSilenceRules{})
	if err != nil || quiet == nil || len(quiet) != 0 {
		t.Fatalf("quiet project = %+v, %v, want an empty list", quiet, err)
	}
}

func withCount(host protocol.DeniedHost, count int, seen time.Time) protocol.DeniedHost {
	host.Count, host.LastSeen = count, seen

	return host
}

// When one node's two topics last saw a destination at the very same instant,
// the node's entry names the lower topic id — a settled answer rather than
// whichever row the database happened to reach first. The rows are written in
// the opposite order to the ids, so an implementation reading physical order
// would name the other one.
func TestProjectDenialsBreakASameInstantTieOnTheTopicID(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	node := enrol(t, store, "laptop").Node.ID

	for _, id := range []string{"top_zz", "top_aa"} {
		if _, err := createTestTopic(ctx, store, Topic{
			ID: id, NodeID: node, Name: id, ProjectID: testProject(t, store, "acme/payments-api"), Repo: "acme/payments-api",
		}); err != nil {
			t.Fatalf("create topic %s: %v", id, err)
		}
		if err := store.RecordTopicDenials(ctx, id, []protocol.DeniedHost{{
			Direction: "egress", Protocol: "tcp", PeerKind: "domain",
			Peer: "registry.npmjs.org", Port: "443", Count: 1, LastSeen: epoch,
		}}, nil); err != nil {
			t.Fatalf("record for %s: %v", id, err)
		}
	}

	denials, err := store.ProjectDenials(ctx, testProject(t, store, "acme/payments-api"), NetworkSilenceRules{})
	if err != nil {
		t.Fatalf("read project denials: %v", err)
	}
	if len(denials) != 1 || len(denials[0].Nodes) != 1 {
		t.Fatalf("denials = %+v, want one destination on one node", denials)
	}
	if denials[0].Nodes[0].TopicID != "top_aa" {
		t.Fatalf("tied topic = %q, want top_aa", denials[0].Nodes[0].TopicID)
	}
}
