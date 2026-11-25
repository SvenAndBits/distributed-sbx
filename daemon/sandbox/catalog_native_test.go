package sandbox

import (
	"strings"
	"testing"
)

func TestCatalogNativeClaudeSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*GrantFile)
		want   string
	}{
		{"shipped", func(*GrantFile) {}, ""},
		{"explicit custom file", func(f *GrantFile) { f.Native = ""; f.Path = "~/custom.json"; f.Object = "custom" }, ""},
		{"unknown native", func(f *GrantFile) { f.Native = "unknown" }, "native: unknown kind"},
		{"wrong object", func(f *GrantFile) { f.Object = "custom" }, "native: claude-code requires"},
		{"wrong access", func(f *GrantFile) { f.Access = "custom" }, "native: claude-code requires"},
		{"wrong refresh", func(f *GrantFile) { f.Refresh = "custom" }, "native: claude-code requires"},
		{"missing expiry", func(f *GrantFile) { f.Expires = "" }, "native: claude-code requires"},
		{"missing scopes", func(f *GrantFile) { f.Scopes = "" }, "native: claude-code requires"},
		{"missing file mapping", func(f *GrantFile) { f.Path = "" }, "path: is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog, err := DefaultCatalog()
			if err != nil {
				t.Fatal(err)
			}
			tc.change(catalog.Services["anthropic"].OAuth.Source)
			err = catalog.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation = %v; want %s", err, tc.want)
			}
		})
	}
}
