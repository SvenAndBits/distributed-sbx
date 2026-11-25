package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestManagedStorageObservationRequiresHubAuthorizationAndGeneration(t *testing.T) {
	api := nodeAPI(t, nil)
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/topics/tpc_private/sandbox-storage?generation=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized observation = %d", response.StatusCode)
	}
	response = do(t, server, http.MethodGet, "/topics/tpc_private/sandbox-storage", nil)
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unbound observation = %d", response.StatusCode)
	}
	response = do(t, server, http.MethodGet, "/topics/tpc_private/sandbox-storage?generation=1", nil)
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("executor without storage returned %d", response.StatusCode)
	}
}
