package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

func TestMCPCatalogNamesFitBothHarnesses(t *testing.T) {
	db := storetest.Open(t)
	gate, err := auth.New(db, auth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	hub := &api.API{Store: db, Auth: gate}
	defer hub.Stop()
	server := httptest.NewServer(hub.Handler())
	defer server.Close()
	token, err := db.CreateOperatorSession(t.Context(), auth.SessionLifetime)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/mcp/catalog", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var catalog struct {
		Tools []struct{ Name string } `json:"tools"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || len(catalog.Tools) == 0 {
		t.Fatalf("catalog: %s %+v", resp.Status, catalog)
	}
	// Both harnesses can expose native provider tools, whose name limit is 64.
	const maxHarnessToolName = 64
	for _, tool := range catalog.Tools {
		for _, prefix := range []string{"mcp__distributed-hub__", "distributed-hub_"} {
			if len(prefix+tool.Name) > maxHarnessToolName {
				t.Errorf("tool %s exceeds %d characters", prefix+tool.Name, maxHarnessToolName)
			}
		}
	}
	if hublink.MCPCallTimeout <= 5*time.Minute || httpapi.MCPHandlerTimeout <= hublink.MCPCallTimeout {
		t.Fatal("MCP HTTP budgets must include approval and tunnel overhead")
	}
}
