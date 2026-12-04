package api

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// Hub configuration and node preparation use the same platform-independent
// catalog validator. Hub validation must retain the native marker even on Linux.
func TestSandboxSharedCatalogValidatesNativeClaudeMapping(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	source := catalog.Services["anthropic"].OAuth.Source
	if source.Native != "claude-code" {
		t.Fatal("shared catalog lost native authority")
	}
	source.Native = "unknown"
	if err := catalog.Validate(); err == nil || !strings.Contains(err.Error(), "native: unknown kind") {
		t.Fatal("hub shared validation accepted an unknown native source")
	}
}
