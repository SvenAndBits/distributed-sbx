package main

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// answer is a hub reply with the given status and body.
func answer(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// The node deletes every sandbox resource whose topic is missing from this
// answer, so anything that is not a hub saying "these survive" has to be an
// error rather than an empty list. Each body below decodes happily into an
// empty slice, and every one of them would wipe a machine if it were returned
// as a claim.
func TestReadSurvivingRefusesEverythingThatIsNotAnAnswer(t *testing.T) {
	t.Parallel()

	for _, refused := range []struct {
		why    string
		status int
		body   string
	}{
		{"a hub that no longer has the route", http.StatusNotFound, ""},
		{"a hub that failed", http.StatusInternalServerError, `{"error":"boom"}`},
		{"a hub that refused the question", http.StatusBadRequest, `{"error":"name the topics"}`},
		{"an empty body", http.StatusOK, ""},
		{"a body with no list in it", http.StatusOK, `{}`},
		{"a list that is explicitly null", http.StatusOK, `{"surviving":null}`},
		{"a body that names some other field", http.StatusOK, `{"topics":["tpc_one"]}`},
		{"a body that is not JSON", http.StatusOK, `<html>proxy error</html>`},
	} {
		got, err := readSurviving(answer(refused.status, refused.body))
		if err == nil {
			t.Errorf("%s was read as a claim of %v; every resource on the machine would go", refused.why, got)
		}
		if got != nil {
			t.Errorf("%s answered %v alongside its error; a caller reading it would delete", refused.why, got)
		}
	}
}

// And the two real answers, which must not be confused with each other: some
// topics survive, or none do. The second is a genuine verdict — the operator
// deleted every topic on this node — and reaping is exactly right for it.
func TestReadSurvivingAcceptsTheAnswersAHubSends(t *testing.T) {
	t.Parallel()

	got, err := readSurviving(answer(http.StatusOK, `{"surviving":["tpc_a","tpc_b"]}`))
	if err != nil {
		t.Fatalf("a good answer was refused: %v", err)
	}
	if !slices.Equal(got, []string{"tpc_a", "tpc_b"}) {
		t.Fatalf("surviving = %v, want both topics", got)
	}

	none, err := readSurviving(answer(http.StatusOK, `{"surviving":[]}`))
	if err != nil {
		t.Fatalf("an empty list is a real answer and was refused: %v", err)
	}
	if none == nil || len(none) != 0 {
		t.Fatalf("surviving = %v, want an empty list that is not nil", none)
	}
}
