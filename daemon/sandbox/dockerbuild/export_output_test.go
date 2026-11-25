package dockerbuild

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestExportOutputPreservesDestinationFailure(t *testing.T) {
	reader, writer := io.Pipe()
	t.Cleanup(func() {
		if err := writer.Close(); err != nil {
			t.Error(err)
		}
	})
	want := errors.New("archive destination unavailable")
	if err := reader.CloseWithError(want); err != nil {
		t.Fatal(err)
	}
	out := &exportOutput{dest: writer}
	n, err := out.Write([]byte("archive bytes"))
	if n != 0 || !errors.Is(err, want) || !strings.Contains(err.Error(), "write project image archive") {
		t.Fatalf("Write = %d, %v; want contextual destination failure", n, err)
	}
	if !errors.Is(out.err, err) {
		t.Fatalf("retained error = %v, want returned error %v", out.err, err)
	}
}

func TestExportOutputWritesArchiveBytes(t *testing.T) {
	var destination bytes.Buffer
	out := &exportOutput{dest: &destination}
	const payload = "archive bytes"
	n, err := out.Write([]byte(payload))
	if err != nil || n != len(payload) || destination.String() != payload || out.err != nil {
		t.Fatalf("Write = %d, %v; destination %q; retained error %v", n, err, destination.String(), out.err)
	}
}
