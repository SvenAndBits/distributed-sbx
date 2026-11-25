package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSandboxFileRejectsInvalidUpstreamIdentityBeforeReadingFiles(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"", "0", "-1", "invalid", "9223372036854775808"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			query := url.Values{"upstreamId": {id}}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/topics/topic/sandbox-file?"+query.Encode(), nil)
			w := httptest.NewRecorder()
			server := &Server{}
			server.topicSandboxFile(w, r)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "upstreamId must be a positive integer") {
				t.Fatalf("invalid upstream identity %q: HTTP %d %s", id, w.Code, w.Body.String())
			}
		})
	}
}
