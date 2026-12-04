package httpapi_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestFileDetailsParsesAnImage(t *testing.T) {
	server, topic := guestFilesAPI(t, nodetest.DiskFiles{})
	root := t.TempDir()
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 17, 29))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "image.png"), imageBytes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"root": {root}, "path": {filepath.Join(root, "image.png")}, "cap": {"33554432"}, "topic": {topic}}
	resp := do(t, server, http.MethodGet, "/files/details?"+query.Encode(), nil)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var result protocol.NodeFileDetails
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || result.Size != int64(imageBytes.Len()) || result.Details.Image == nil || result.Details.Image.Width != 17 || result.Details.Image.Height != 29 {
		t.Fatalf("image details: status=%d body=%s", resp.StatusCode, body)
	}
}

func TestFileDetailsValidation(t *testing.T) {
	server, topic := guestFilesAPI(t, nodetest.DiskFiles{})
	root := t.TempDir()
	path := filepath.Join(root, "text.txt")
	if err := os.WriteFile(path, []byte("plain text"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, cap string
		status          int
	}{
		{"unsupported", path, "33554432", http.StatusOK},
		{"missing cap", path, "", http.StatusBadRequest},
		{"negative cap", path, "-1", http.StatusBadRequest},
		{"invalid cap", path, "text", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{"root": {root}, "path": {tc.path}, "cap": {tc.cap}, "topic": {topic}}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/files/details?"+q.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			if tc.status == http.StatusOK {
				var result protocol.NodeFileDetails
				if err := json.Unmarshal(body, &result); err != nil {
					t.Fatal(err)
				}
				if result.Size != 10 || result.Details.Kind != protocol.FileKindOther {
					t.Fatalf("result=%+v", result)
				}
			}
		})
	}
}
