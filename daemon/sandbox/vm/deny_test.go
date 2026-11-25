package vm

import (
	"bufio"
	"os"
	"testing"
	"time"
)

func TestParseDenyLine(t *testing.T) {
	const prefix = `2026-08-10T09:14:07.551002Z  WARN microsandbox::network::policy::denial: `

	cases := []struct {
		name string
		line string
		want *DenyEvent
	}{
		{
			name: "denied, every field",
			line: prefix + `event="network_policy_denied" direction="egress" protocol="tcp" peer_kind="address" peer="1.1.1.1" port="443" hostname="" verdict="deny" denials=1`,
			want: &DenyEvent{
				Event: eventDenied, Direction: "egress", Protocol: "tcp",
				PeerKind: "address", Peer: "1.1.1.1", Port: "443", Hostname: "",
				Verdict: "deny", Denials: 1,
			},
		},
		{
			name: "flush carries the whole window",
			line: prefix + `event="network_policy_denied_flush" direction="egress" protocol="tcp" peer_kind="address" peer="1.1.1.1" port="443" hostname="" verdict="deny" denials=19`,
			want: &DenyEvent{
				Event: eventDeniedFlush, Direction: "egress", Protocol: "tcp",
				PeerKind: "address", Peer: "1.1.1.1", Port: "443", Verdict: "deny", Denials: 19,
			},
		},
		{
			name: "limiter saturated names how many were dropped",
			line: prefix + `event="network_policy_denial_limiter_saturated" direction="egress" protocol="tcp" peer_kind="address" peer="" port="" hostname="" verdict="deny" denials=37`,
			want: &DenyEvent{
				Event: eventLimiterSaturated, Direction: "egress", Protocol: "tcp",
				PeerKind: "address", Verdict: "deny", Denials: 37,
			},
		},
		{
			name: "field order does not matter",
			line: prefix + `denials=3 peer="8.8.8.8" event="network_policy_denied" port="53" protocol="udp" direction="egress" peer_kind="address" hostname="" verdict="deny"`,
			want: &DenyEvent{
				Event: eventDenied, Direction: "egress", Protocol: "udp",
				PeerKind: "address", Peer: "8.8.8.8", Port: "53", Verdict: "deny", Denials: 3,
			},
		},
		{
			name: "hostile hostname with escaped quote, backslash, newline and unicode",
			line: prefix + `event="network_policy_denied" direction="egress" protocol="tcp" peer_kind="domain" peer="evil\"; rm -rf /\n\\\u{7f}.example.com" port="443" hostname="evil\"; rm -rf /\n\\\u{7f}.example.com" verdict="deny" denials=1`,
			want: &DenyEvent{
				Event: eventDenied, Direction: "egress", Protocol: "tcp",
				PeerKind: "domain",
				Peer:     "evil\"; rm -rf /\n\\\x7f.example.com",
				Port:     "443",
				Hostname: "evil\"; rm -rf /\n\\\x7f.example.com",
				Verdict:  "deny", Denials: 1,
			},
		},
		{
			name: "unknown event is ignored, not errored",
			line: prefix + `event="network_policy_rotated" peer="x" denials=5`,
			want: nil,
		},
		{
			name: "a line with no deny target is not a denial",
			line: `2026-08-10T09:14:09.900771Z  INFO microsandbox::guest: agent heartbeat ok denials=9`,
			want: nil,
		},
		{
			name: "a differently-targeted line under the same module is ignored",
			line: `2026-08-10T09:15:01Z  WARN microsandbox::network::policy::rotation: event="network_policy_denied" peer="x" denials=5`,
			want: nil,
		},
		{
			name: "malformed: denials is not an integer",
			line: prefix + `event="network_policy_denied" peer="1.1.1.1" port="443" denials=lots`,
			want: nil,
		},
		{
			name: "malformed: denials is missing",
			line: prefix + `event="network_policy_denied" peer="1.1.1.1" port="443" verdict="deny"`,
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseDenyLine(tc.line)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("want nil, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("want %+v, got nil", tc.want)
			}
			if *got != *tc.want {
				t.Fatalf("mismatch\n got %+v\nwant %+v", *got, *tc.want)
			}
		})
	}
}

// TestAggregateSumsDenialsNotLines pins the counting contract: a denied line and
// its flush for one destination total the packets, not the lines.
func TestAggregateSumsDenialsNotLines(t *testing.T) {
	const prefix = `2026-08-10T09:14:07Z  WARN microsandbox::network::policy::denial: `
	lines := []string{
		prefix + `event="network_policy_denied" direction="egress" protocol="tcp" peer_kind="address" peer="1.1.1.1" port="443" hostname="api.example.com" denials=1`,
		prefix + `event="network_policy_denied_flush" direction="egress" protocol="tcp" peer_kind="address" peer="1.1.1.1" port="443" hostname="api.example.com" denials=19`,
	}

	agg := NewDenyAggregator(func() time.Time { return time.Unix(1000, 0) })
	for _, line := range lines {
		agg.Observe(ParseDenyLine(line))
	}

	hosts := agg.Snapshot()
	if len(hosts) != 1 {
		t.Fatalf("want one destination, got %d: %+v", len(hosts), hosts)
	}
	// Two lines, twenty packets: the contract is the sum, never the line count.
	if hosts[0].Count != 20 {
		t.Fatalf("count = %d, want 20 (1 + 19, not 2 lines)", hosts[0].Count)
	}
	if hosts[0].Peer != "1.1.1.1" || hosts[0].Port != "443" {
		t.Fatalf("destination = %s:%s, want 1.1.1.1:443", hosts[0].Peer, hosts[0].Port)
	}
	if hosts[0].Direction != "egress" || hosts[0].Protocol != "tcp" ||
		hosts[0].PeerKind != "address" || hosts[0].Hostname != "api.example.com" {
		t.Fatalf("evidence = %+v, want the opening event's evidence retained", hosts[0])
	}
	if !hosts[0].LastSeen.Equal(time.Unix(1000, 0).UTC()) {
		t.Fatalf("lastSeen = %v, want the aggregator's clock", hosts[0].LastSeen)
	}
}

func TestAggregateKeepsPolicyDimensionsDistinct(t *testing.T) {
	agg := NewDenyAggregator(time.Now)
	for _, event := range []*DenyEvent{
		{Event: eventDenied, Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "1.1.1.1", Port: "53", Denials: 1},
		{Event: eventDenied, Direction: "egress", Protocol: "udp", PeerKind: "address", Peer: "1.1.1.1", Port: "53", Denials: 2},
		{Event: eventDenied, Direction: "ingress", Protocol: "tcp", PeerKind: "address", Peer: "1.1.1.1", Port: "53", Denials: 3},
	} {
		agg.Observe(event)
	}
	if got := len(agg.Snapshot()); got != 3 {
		t.Fatalf("policy-distinct denials collapsed to %d rows, want 3", got)
	}
}

func TestAggregateKeepsHostnamesOnOnePeerDistinct(t *testing.T) {
	agg := NewDenyAggregator(time.Now)
	for _, event := range []*DenyEvent{
		{Event: eventDenied, Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "1.1.1.1", Port: "443", Hostname: "api.example.com", Denials: 1},
		{Event: eventDenied, Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "1.1.1.1", Port: "443", Hostname: "cdn.example.com", Denials: 2},
	} {
		agg.Observe(event)
	}

	hosts := agg.Snapshot()
	if len(hosts) != 2 {
		t.Fatalf("shared peer collapsed to %d rows, want two hostnames: %+v", len(hosts), hosts)
	}
	counts := map[string]int{}
	for _, host := range hosts {
		counts[host.Hostname] = host.Count
	}
	if counts["api.example.com"] != 1 || counts["cdn.example.com"] != 2 {
		t.Fatalf("hostname counts = %v, want api=1 and cdn=2", counts)
	}
}

// TestAggregateFixture drives the parser and aggregator over recorded output
// from the fork's proven runtime. The captured lines keep the parser and
// aggregation path cheap to exercise without booting the live fork suite.
func TestAggregateFixture(t *testing.T) {
	f, err := os.Open("testdata/runtime-denials.log")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	agg := NewDenyAggregator(func() time.Time { return time.Unix(2000, 0) })
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		agg.Observe(ParseDenyLine(scanner.Text()))
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}

	totals := map[string]int{}
	for _, h := range agg.Snapshot() {
		totals[h.Peer+":"+h.Port] = h.Count
	}

	want := map[string]int{
		"1.1.1.1:443":         20, // 1 denied + 19 flushed
		"api.example.com:443": 5,  // 1 denied + 4 flushed
		"8.8.8.8:53":          2,
		"evil\"; DROP TABLE hosts;--\n.example.com:443": 1,
	}
	for key, count := range want {
		if totals[key] != count {
			t.Errorf("%q: count = %d, want %d", key, totals[key], count)
		}
	}
	if len(totals) != len(want) {
		t.Errorf("destinations = %d (%v), want %d", len(totals), totals, len(want))
	}

	// The saturated line's dropped packets are recorded, not attributed to a
	// phantom destination.
	if agg.Dropped() != 37 {
		t.Errorf("dropped = %d, want 37", agg.Dropped())
	}
	if saturation := agg.Saturation(); saturation == nil || saturation.Count != 37 ||
		!saturation.LastSeen.Equal(time.Unix(2000, 0).UTC()) {
		t.Errorf("saturation = %+v, want count 37 at the aggregator's clock", saturation)
	}
	for key := range totals {
		if key == ":" {
			t.Errorf("an empty destination leaked into the per-host totals")
		}
	}
}
