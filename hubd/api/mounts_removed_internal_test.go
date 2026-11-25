package api

import (
	"strings"
	"testing"
)

// The MCP catalog offers no stored-item or mount tool.
func TestMCPCatalogHasNoMountTools(t *testing.T) {
	t.Parallel()
	tools, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	removed := map[string]bool{
		"list_stored_items": true, "create_stored_item": true, "get_stored_item": true, "set_stored_item_scope": true,
		"delete_stored_item": true, "list_item_versions": true, "commit_item_version": true, "restore_item_version": true,
		"get_item_manifest": true, "get_item_file_details": true, "start_mount_manifest": true,
		"add_mount_manifest_entries": true, "cancel_mount_manifest": true, "list_topic_mounts": true,
		"attach_item": true, "set_mount_mode": true, "detach_item": true,
	}
	for _, tool := range tools {
		if removed[tool.Name] || strings.Contains(tool.Binding.Pattern, "/api/mount-") || strings.HasSuffix(tool.Binding.Pattern, "/mounts") {
			t.Errorf("catalog still offers %s (%s)", tool.Name, tool.Binding.Pattern)
		}
	}
}
