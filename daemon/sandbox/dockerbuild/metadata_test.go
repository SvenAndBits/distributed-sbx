package dockerbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportMetadataMustIdentifyTheCompletedImage(t *testing.T) {
	for _, test := range []struct{ name, raw, want string }{
		{"missing", "", "read the build's metadata"},
		{"truncated", `{"containerimage.digest":`, "decode the build's metadata"},
		{"empty", `{}`, "names no image digest"},
		{"invalid", `{"containerimage.digest":"not-a-digest"}`, "invalid image digest"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "metadata.json")
			if test.raw != "" {
				if err := os.WriteFile(path, []byte(test.raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := builtDigest(path); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("metadata error = %v, want %s", err, test.want)
			}
		})
	}
}
