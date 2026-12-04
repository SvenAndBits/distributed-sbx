package vm

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const rejectionTarget = "microsandbox::network::policy::rejection"

// PolicyRejection is the fork's policy_rejection JSON field. It contains metadata,
// never the rejected payload or credential value.
type PolicyRejection struct {
	Reason        string  `json:"reason"`
	Host          string  `json:"host"`
	DestPort      *uint16 `json:"dest_port"`
	SecretEnvVar  string  `json:"secret_env_var"`
	Protocol      string  `json:"protocol"`
	Action        string  `json:"action"`
	Location      string  `json:"location"`
	MatchForm     string  `json:"match_form"`
	HTTP2StreamID *uint32 `json:"http2_stream_id"`
}

// ParsePolicyRejectionLine decodes one compact JSON object after the exact
// tracing target. JSON decoding preserves spaces and escaped quotes in metadata.
func ParsePolicyRejectionLine(line string) *PolicyRejection {
	prefix, rest, found := strings.Cut(line, ": ")
	// Caller validation: other tracing targets and operational errors are not rejections.
	if !found || (prefix != rejectionTarget && !strings.HasSuffix(prefix, " "+rejectionTarget)) {
		return nil
	}
	at := strings.Index(rest, " policy_rejection=")
	// Caller validation: consume only the canonical structured field.
	if at < 0 {
		return nil
	}
	var raw json.RawMessage
	if err := json.NewDecoder(strings.NewReader(rest[at+len(" policy_rejection="):])).Decode(&raw); err != nil {
		return nil // Caller validation: incomplete or malformed JSON cannot produce a notice.
	}
	var fields map[string]json.RawMessage
	var e PolicyRejection
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &e) != nil {
		return nil // Caller validation: field types must match the runtime contract.
	}
	for _, name := range []string{"reason", "host", "dest_port", "secret_env_var", "protocol", "action", "location", "match_form", "http2_stream_id"} {
		// Caller validation: all metadata fields must be present, including nullable integers.
		if value, ok := fields[name]; !ok || (string(value) == "null" && name != "dest_port" && name != "http2_stream_id") {
			return nil
		}
	}
	// Caller validation: reject unsupported reasons, enum values and out-of-contract metadata.
	if e.Reason != "secret_not_permitted" || !oneOf(e.Protocol, "http/1.1", "http/2", "opaque") ||
		!oneOf(e.Action, "block", "block-and-log", "block-and-terminate") ||
		!oneOf(e.Location, "header", "query", "authorization_basic", "body", "chunk_metadata", "trailer", "unknown") ||
		!oneOf(e.MatchForm, "raw", "percent_decoded", "json_unescaped", "basic_auth_decoded") ||
		utf8.RuneCountInString(e.Host) > 253 || utf8.RuneCountInString(e.SecretEnvVar) > 128 ||
		(e.HTTP2StreamID != nil && (*e.HTTP2StreamID == 0 || *e.HTTP2StreamID > 0x7fffffff || e.Protocol != "http/2")) {
		return nil
	}
	return &e
}

func oneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

// Notice uses an unambiguous tuple key: repeated rejections update the existing
// topic notice even when port, action or HTTP/2 stream changes.
func (e PolicyRejection) Notice(topic string) protocol.Notice {
	key := "sandbox-policy:" + strconv.Quote(e.Reason) + ":" + strconv.Quote(e.Host) + ":" + strconv.Quote(e.SecretEnvVar)
	var detail strings.Builder
	fmt.Fprintf(&detail, "Host: %s; secret: %s; protocol: %s; action: %s; location: %s; match: %s", strconv.Quote(e.Host), strconv.Quote(e.SecretEnvVar), e.Protocol, e.Action, e.Location, e.MatchForm)
	if e.DestPort != nil {
		fmt.Fprintf(&detail, "; destination port: %d", *e.DestPort)
	}
	if e.HTTP2StreamID != nil {
		fmt.Fprintf(&detail, "; HTTP/2 stream: %d", *e.HTTP2StreamID)
	}
	return protocol.Notice{TopicID: topic, Source: "sandbox-policy", Key: key, Title: "Sandbox request blocked: secret not permitted", Detail: detail.String()}
}
