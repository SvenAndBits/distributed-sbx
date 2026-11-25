package gitlab

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestObservedRateLimitKeepsSuccessfulResponseAndStopsFurtherRequests(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("PRIVATE-TOKEN") != "account" {
			t.Error("missing account token")
		}
		w.Header().Set("RateLimit-Remaining", "0")
		w.Header().Set("RateLimit-Reset", "4102444800")
		w.Header().Set("Retry-After", "45")
		writeResponse(t, w, `{"id":1,"username":"operator"}`)
	}))
	t.Cleanup(server.Close)
	client, err := New(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	var observed *APIError
	client = client.WithRateLimitObserver(func(state *APIError) { observed = state })
	user, err := client.User(t.Context(), "account")
	if err != nil || user.ID != 1 || observed == nil || !observed.RateLimited() || observed.RetryAfter != 45*time.Second || observed.RateLimitReset.Unix() != 4102444800 {
		t.Fatalf("successful exhausted response lost: %+v,%v; budget=%+v", user, err, observed)
	}
	_, err = client.User(t.Context(), "account")
	var limited *APIError
	if !errors.As(err, &limited) || !limited.RateLimited() || requests.Load() != 1 || err.Error() != "GitLab connection rate limit reached" {
		t.Fatalf("operation made another request after exhausted budget: %v; requests=%d", err, requests.Load())
	}
}

func TestObservedCatalogDiscardsIncompleteLastBudgetPage(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Query().Get("page") != "1" {
			t.Error("catalog fetched a later page after exhausting budget")
		}
		w.Header().Set("RateLimit-Remaining", "0")
		w.Header().Set("X-Next-Page", "2")
		writeResponse(t, w, `[{"id":1,"path_with_namespace":"Group/Repo"}]`)
	}))
	t.Cleanup(server.Close)
	client, err := New(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	var observed *APIError
	client = client.WithRateLimitObserver(func(state *APIError) { observed = state })
	projects, err := client.Projects(t.Context(), "account")
	if err == nil || projects != nil || observed == nil || requests.Load() != 1 {
		t.Fatalf("partial catalog escaped budget gate: %+v,%v; requests=%d", projects, err, requests.Load())
	}
}
