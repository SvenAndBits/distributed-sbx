package vm

import (
	"strconv"
	"strings"
	"testing"
)

const canonicalRejection = `2026-10-13T12:34:56Z  WARN microsandbox::network::policy::rejection: policy rejected request policy_rejection={"reason":"secret_not_permitted","host":"api.example.com","dest_port":443,"secret_env_var":"API_TOKEN","protocol":"http/1.1","action":"block","location":"header","match_form":"raw","http2_stream_id":null}`

func TestParsePolicyRejectionLine(t *testing.T) {
	e := ParsePolicyRejectionLine(canonicalRejection)
	if e == nil || e.Host != "api.example.com" || e.SecretEnvVar != "API_TOKEN" || e.DestPort == nil || *e.DestPort != 443 || e.HTTP2StreamID != nil {
		t.Fatalf("canonical event: %+v", e)
	}
	quoted := strings.Replace(canonicalRejection, `api.example.com`, `a\" b\\c\n.example`, 1)
	e = ParsePolicyRejectionLine(quoted)
	if e == nil || e.Host != "a\" b\\c\n.example" {
		t.Fatalf("escaped metadata: %+v", e)
	}
	if strings.Contains(e.Notice("topic").Detail, "\n") {
		t.Fatal("notice contains an unescaped metadata newline")
	}
	for _, action := range []string{"block", "block-and-log", "block-and-terminate"} {
		if ParsePolicyRejectionLine(strings.Replace(canonicalRejection, `"action":"block"`, `"action":"`+action+`"`, 1)) == nil {
			t.Fatalf("action %q rejected", action)
		}
	}
	h2 := strings.ReplaceAll(strings.Replace(canonicalRejection, "http/1.1", "http/2", 1), `"http2_stream_id":null`, `"http2_stream_id":3`)
	if e = ParsePolicyRejectionLine(h2); e == nil || e.HTTP2StreamID == nil || *e.HTTP2StreamID != 3 {
		t.Fatalf("HTTP/2: %+v", e)
	}
	withheld := strings.ReplaceAll(strings.ReplaceAll(strings.Replace(canonicalRejection, `"dest_port":443`, `"dest_port":null`, 1), `api.example.com`, ""), "API_TOKEN", "")
	if ParsePolicyRejectionLine(withheld) == nil {
		t.Fatal("withheld metadata rejected")
	}
}

func TestPolicyRejectionRejectsMalformedMetadata(t *testing.T) {
	jsonStart := strings.Index(canonicalRejection, "={") + 1
	cases := map[string]string{
		"target suffix":     strings.Replace(canonicalRejection, rejectionTarget, rejectionTarget+"_other", 1),
		"target prefix":     strings.Replace(canonicalRejection, rejectionTarget, "other::"+rejectionTarget, 1),
		"operational error": `WARN microsandbox::network::tls: PermissionDenied`,
		"field suffix":      strings.Replace(canonicalRejection, "policy_rejection=", "other_policy_rejection=", 1),
		"quoted JSON":       canonicalRejection[:jsonStart] + strconv.Quote(canonicalRejection[jsonStart:]),
		"target in message": "WARN other::target: message " + canonicalRejection,
		"truncated":         canonicalRejection[:len(canonicalRejection)-1],
		"wrong reason":      strings.Replace(canonicalRejection, "secret_not_permitted", "tls_error", 1),
		"wrong protocol":    strings.Replace(canonicalRejection, "http/1.1", "tcp", 1),
		"wrong action":      strings.Replace(canonicalRejection, `"action":"block"`, `"action":"allow"`, 1),
		"wrong location":    strings.Replace(canonicalRejection, `"location":"header"`, `"location":"payload"`, 1),
		"wrong match":       strings.Replace(canonicalRejection, `"match_form":"raw"`, `"match_form":"decoded"`, 1),
		"wrong host type":   strings.Replace(canonicalRejection, `"host":"api.example.com"`, `"host":12`, 1),
		"null host":         strings.Replace(canonicalRejection, `"host":"api.example.com"`, `"host":null`, 1),
		"missing port":      strings.Replace(canonicalRejection, `"dest_port":443,`, "", 1),
		"overflow port":     strings.Replace(canonicalRejection, `"dest_port":443`, `"dest_port":65536`, 1),
		"negative port":     strings.Replace(canonicalRejection, `"dest_port":443`, `"dest_port":-1`, 1),
		"fraction port":     strings.Replace(canonicalRejection, `"dest_port":443`, `"dest_port":4.5`, 1),
		"stream on HTTP1":   strings.Replace(canonicalRejection, `"http2_stream_id":null`, `"http2_stream_id":3`, 1),
		"overflow stream":   strings.Replace(strings.Replace(canonicalRejection, "http/1.1", "http/2", 1), `"http2_stream_id":null`, `"http2_stream_id":2147483648`, 1),
		"long host":         strings.Replace(canonicalRejection, "api.example.com", strings.Repeat("é", 254), 1),
		"long secret":       strings.Replace(canonicalRejection, "API_TOKEN", strings.Repeat("é", 129), 1),
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			if e := ParsePolicyRejectionLine(line); e != nil {
				t.Fatalf("accepted malformed metadata: %+v", e)
			}
		})
	}
}

func TestPolicyRejectionNoticeIdentity(t *testing.T) {
	e := ParsePolicyRejectionLine(canonicalRejection)
	first := e.Notice("topic-a")
	e.Action = "block-and-terminate"
	e.DestPort = nil
	second := e.Notice("topic-a")
	if first.Source != "sandbox-policy" || !strings.HasPrefix(first.Key, "sandbox-policy:") || first.Key != second.Key || first.Detail == second.Detail || first.TopicID != "topic-a" || first.Cleared {
		t.Fatalf("notice identity: %+v / %+v", first, second)
	}
	e.Host = "other.example.com"
	if e.Notice("topic-a").Key == first.Key {
		t.Fatal("different host reused key")
	}
	e.Host = "api.example.com"
	e.SecretEnvVar = "OTHER_TOKEN"
	if e.Notice("topic-a").Key == first.Key {
		t.Fatal("different secret reused key")
	}
}
