package vm

// Deny events. The forked microsandbox runtime writes one structured tracing
// line per network denial to the sandbox's runtime log, under the target
// `microsandbox::network::policy::denial`. This file parses those lines and
// sums them per destination.
//
// It is deliberately free of the SDK: parsing a line and summing counts needs
// no VM, so it is untagged and runs in `make ci`, and the tag-gated reader
// (reader.go) is the only part that touches a running sandbox. The producer
// format is a contract set upstream in the fork, not re-derived here — see the
// event constants below.

import (
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// denyTarget is the tracing target the fork attaches to every deny line. A line
// without it is not a denial and is ignored.
const denyTarget = "microsandbox::network::policy::denial"

// The three event types the fork emits, in the `event=` field. Any other value
// — including one a newer fork adds — is ignored, not an error.
const (
	// eventDenied is a denial, the first of a window toward a destination.
	eventDenied = "network_policy_denied"
	// eventDeniedFlush is a window's accumulated tally, flushed at teardown or
	// when the destination goes quiet. Its `denials` is the whole window.
	eventDeniedFlush = "network_policy_denied_flush"
	// eventLimiterSaturated says the 1024-destination limiter is full and
	// `denials` further denials were dropped without a destination to name.
	eventLimiterSaturated = "network_policy_denial_limiter_saturated"
)

// DenyEvent is one parsed deny line. The fields mirror the fork's format
// one-for-one; Denials is the count THIS line accounts for, which a consumer
// sums — it never counts lines and never adds one.
type DenyEvent struct {
	Event     string
	Direction string
	Protocol  string
	PeerKind  string
	Peer      string
	Port      string
	Hostname  string
	Verdict   string
	Denials   int
}

// ParseDenyLine parses one runtime-log line into a DenyEvent, or returns nil
// for a line that is not a deny event this consumer understands: no deny
// target, or an `event=` value that is not one of the three known types. It is
// tolerant of the tracing prefix (timestamp, level, target) and of field
// order, and it unescapes quoted values so a hostile hostname carrying quotes
// or control characters is read back whole.
func ParseDenyLine(line string) *DenyEvent {
	at := strings.Index(line, denyTarget)
	if at < 0 {
		return nil
	}
	fields := parseFields(line[at+len(denyTarget):])

	switch fields["event"] {
	case eventDenied, eventDeniedFlush, eventLimiterSaturated:
	default:
		return nil
	}

	// A missing or non-integer `denials` is a malformed line, not a zero-count
	// denial: dropping it is safer than inventing a count the runtime did not
	// state. The fork always sets it.
	denials, err := strconv.Atoi(fields["denials"])
	if err != nil {
		return nil
	}

	return &DenyEvent{
		Event:     fields["event"],
		Direction: fields["direction"],
		Protocol:  fields["protocol"],
		PeerKind:  fields["peer_kind"],
		Peer:      fields["peer"],
		Port:      fields["port"],
		Hostname:  fields["hostname"],
		Verdict:   fields["verdict"],
		Denials:   denials,
	}
}

// parseFields walks `key=value` pairs, where a value is either a
// double-quoted, backslash-escaped string or a bare token running to the next
// space (which is how the runtime writes the integer `denials`). Order does not
// matter; unknown keys are kept and simply never read.
func parseFields(s string) map[string]string {
	fields := make(map[string]string)
	i := 0
	for i < len(s) {
		// Skip to the start of a key: a letter or underscore.
		for i < len(s) && !isKeyStart(s[i]) {
			i++
		}
		keyStart := i
		for i < len(s) && isKeyChar(s[i]) {
			i++
		}
		if i >= len(s) || s[i] != '=' || i == keyStart {
			// Not a `key=` here; advance so we cannot loop forever.
			if i == keyStart {
				i++
			}
			continue
		}
		key := s[keyStart:i]
		i++ // consume '='

		if i < len(s) && s[i] == '"' {
			value, next := scanQuoted(s, i)
			fields[key] = value
			i = next
			continue
		}
		valStart := i
		for i < len(s) && s[i] != ' ' {
			i++
		}
		fields[key] = s[valStart:i]
	}
	return fields
}

// scanQuoted reads a double-quoted, backslash-escaped value beginning at s[i]
// (which is the opening quote) and returns the unescaped value and the index
// just past the closing quote.
func scanQuoted(s string, i int) (string, int) {
	var b strings.Builder
	i++ // opening quote
	for i < len(s) {
		c := s[i]
		if c == '"' {
			return b.String(), i + 1
		}
		if c == '\\' && i+1 < len(s) {
			r, next := unescape(s, i)
			b.WriteString(r)
			i = next
			continue
		}
		b.WriteByte(c)
		i++
	}
	// Unterminated quote: take what we have. A truncated line is malformed, and
	// the caller's denials parse will usually reject it anyway.
	return b.String(), i
}

// unescape decodes one backslash escape at s[i] (the backslash), returning the
// decoded text and the index past it. It handles the sequences Rust's debug
// formatter emits — \" \\ \n \r \t \0 and \u{XX} — and passes anything else
// through with its backslash, so an unknown escape is never silently dropped.
func unescape(s string, i int) (string, int) {
	switch s[i+1] {
	case '"':
		return "\"", i + 2
	case '\\':
		return "\\", i + 2
	case 'n':
		return "\n", i + 2
	case 'r':
		return "\r", i + 2
	case 't':
		return "\t", i + 2
	case '0':
		return "\x00", i + 2
	case 'u':
		if i+2 < len(s) && s[i+2] == '{' {
			end := strings.IndexByte(s[i+2:], '}')
			if end >= 0 {
				hex := s[i+3 : i+2+end]
				if cp, err := strconv.ParseUint(hex, 16, 32); err == nil {
					return string(rune(cp)), i + 3 + end
				}
			}
		}
	}
	return "\\", i + 1
}

func isKeyStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isKeyChar(c byte) bool {
	return isKeyStart(c) || (c >= '0' && c <= '9')
}

// DenyAggregator sums deny events per destination for one topic, keeping the
// running total and the last time each destination was seen. One aggregator
// belongs to one sandbox's reader.
//
// The sum is the whole point: a consumer adds each line's `denials`, so a
// flushed window of nineteen packets and the one that opened it total twenty,
// not two. Counting lines would undercount by exactly the amount the fork went
// to the trouble of tallying.
type DenyAggregator struct {
	now   func() time.Time
	hosts map[denyKey]*denyTotal
	// dropped is the sum of denials the runtime's limiter could not attribute
	// to a destination (the saturated event). It is a truthful record of
	// undercount; the per-destination totals are otherwise complete.
	dropped int
	// droppedLastSeen is when the most recent saturation event was observed.
	droppedLastSeen time.Time
}

type denyKey struct {
	direction string
	protocol  string
	peerKind  string
	peer      string
	port      string
	hostname  string
}

type denyTotal struct {
	count    int
	lastSeen time.Time
}

// NewDenyAggregator returns an empty aggregator that stamps last-seen times
// from now.
func NewDenyAggregator(now func() time.Time) *DenyAggregator {
	if now == nil {
		now = time.Now
	}
	return &DenyAggregator{now: now, hosts: make(map[denyKey]*denyTotal)}
}

// Observe folds one event into the totals. A saturated event names no
// destination, so its count goes to the dropped tally rather than inventing a
// host with an empty peer.
func (a *DenyAggregator) Observe(e *DenyEvent) {
	if e == nil {
		return
	}
	if e.Event == eventLimiterSaturated {
		a.dropped += e.Denials
		a.droppedLastSeen = a.now().UTC()
		return
	}
	key := denyKey{
		direction: e.Direction,
		protocol:  e.Protocol,
		peerKind:  e.PeerKind,
		peer:      e.Peer,
		port:      e.Port,
		hostname:  e.Hostname,
	}
	t, ok := a.hosts[key]
	if !ok {
		t = &denyTotal{}
		a.hosts[key] = t
	}
	t.count += e.Denials
	t.lastSeen = a.now().UTC()
}

// Dropped is the summed count of denials the limiter could not attribute. Zero
// unless the 1024-destination limiter saturated.
func (a *DenyAggregator) Dropped() int { return a.dropped }

// Saturation returns the runtime's unattributed-denial warning, or nil when
// its destination limiter has not saturated.
func (a *DenyAggregator) Saturation() *protocol.DenialSaturation {
	if a.dropped == 0 {
		return nil
	}
	return &protocol.DenialSaturation{Count: a.dropped, LastSeen: a.droppedLastSeen}
}

// Empty reports whether nothing has been attributed to a destination yet.
func (a *DenyAggregator) Empty() bool { return len(a.hosts) == 0 }

// Snapshot returns the current per-destination totals. Order is not defined.
func (a *DenyAggregator) Snapshot() []protocol.DeniedHost {
	hosts := make([]protocol.DeniedHost, 0, len(a.hosts))
	for key, t := range a.hosts {
		hosts = append(hosts, protocol.DeniedHost{
			Direction: key.direction,
			Protocol:  key.protocol,
			PeerKind:  key.peerKind,
			Peer:      key.peer,
			Port:      key.port,
			Hostname:  key.hostname,
			Count:     t.count,
			LastSeen:  t.lastSeen,
		})
	}
	return hosts
}
