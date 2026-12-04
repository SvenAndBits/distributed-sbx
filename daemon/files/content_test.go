package files_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

func TestContentReadAcceptsCapAndPropagatesFailure(t *testing.T) {
	content, err := files.ReadContent(bytes.NewReader(make([]byte, files.MaxTransfer)))
	if err != nil || len(content) != files.MaxTransfer {
		t.Fatalf("at-cap read = %d bytes: %v", len(content), err)
	}
	root := t.TempDir()
	at := filepath.Join(root, "closed")
	if err := os.WriteFile(at, []byte("unreadable"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := os.Open(at)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if content, err := files.ReadContent(io.MultiReader(strings.NewReader("partial"), r)); err == nil || content != nil {
		t.Fatalf("failed read returned %q: %v", content, err)
	}
}
