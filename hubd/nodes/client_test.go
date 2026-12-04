package nodes_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
)

func TestNodeHTTPClientNeverRedirectsCredentials(t *testing.T) {
	var captured atomic.Int32
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { captured.Add(1); w.WriteHeader(http.StatusOK) }))
	defer capture.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer node-secret" {
				t.Error("test did not send a node credential")
			}
			http.Redirect(w, r, capture.URL+"/capture", status)
		}))
		base := &http.Client{Timeout: time.Second, Transport: origin.Client().Transport}
		client := nodes.HTTPClient(base)
		if client.Timeout != base.Timeout || client.Transport != base.Transport || base.CheckRedirect != nil {
			t.Fatal("node client modified caller configuration")
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer node-secret")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		origin.Close()
		if response.StatusCode != status {
			t.Fatalf("redirect %d became %d", status, response.StatusCode)
		}
	}
	if captured.Load() != 0 {
		t.Fatal("a node redirect reached a different listener")
	}
}
