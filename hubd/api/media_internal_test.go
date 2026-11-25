package api

import "testing"

func TestMediaMCPExclusionAndStrongValidators(t *testing.T) {
	if got := mcpNotExposed["POST /api/media-links"]; got != "Short-lived bearer link for the operator's player" {
		t.Fatalf("exclusion = %q", got)
	}
	for _, value := range []string{`W/"weak"`, "Mon, 09 Nov 2026 12:00:00 GMT", "", `"a"b"`, "\"line\nfeed\""} {
		if strongMediaETag(value) {
			t.Errorf("accepted non-strong validator %q", value)
		}
	}
	if !strongMediaETag(`"snapshot"`) {
		t.Fatal("rejected strong validator")
	}
}
