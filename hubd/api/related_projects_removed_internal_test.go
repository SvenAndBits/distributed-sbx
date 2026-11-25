package api

import "testing"

func TestMCPCatalogHasNoRelatedProjectTools(t *testing.T) {
	t.Parallel()
	tools, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	removed := map[string]bool{
		"list_project_snapshots": true, "add_project_snapshot": true, "replace_project_snapshot": true,
		"remove_project_snapshot": true, "retry_project_snapshot": true,
	}
	for _, tool := range tools {
		if removed[tool.Name] {
			t.Errorf("MCP catalog still offers %s", tool.Name)
		}
	}
}
