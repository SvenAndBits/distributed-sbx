package httpapi_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

func TestClipboardImageUploadBoundsAndInterruptedBody(t *testing.T) {
	dir := t.TempDir()
	server, topic := guestFilesAPI(t, &recordingFiles{clipboardDir: dir})
	route := "/files/clipboard-image?topic=" + topic + ""
	send := func(body io.Reader, token, typ string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+route, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", typ)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	noImage := func(resp *http.Response, status int) {
		t.Helper()
		var refused map[string]string
		decodeBody(t, resp, status, &refused)
		if refused["path"] != "" || refused["error"] == "" {
			t.Fatalf("clipboard refusal = %v, want error without path", refused)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("clipboard refusal left output: %v, %v", entries, err)
		}
	}

	var result struct{ Path string }
	decodeBody(t, send(io.LimitReader(zeros{}, files.MaxTransfer), testToken, "image/png"), http.StatusCreated, &result)
	if info, err := os.Stat(result.Path); err != nil || result.Path != filepath.Join(dir, "clipboard.png") || info.Size() != files.MaxTransfer {
		t.Fatalf("upload at limit = %q, %v, %v", result.Path, info, err)
	}
	if err := os.Remove(result.Path); err != nil {
		t.Fatal(err)
	}
	noImage(send(io.LimitReader(zeros{}, files.MaxTransfer+1), testToken, "image/png"), http.StatusRequestEntityTooLarge)
	noImage(send(strings.NewReader("not an image"), testToken, "image/svg+xml"), http.StatusUnsupportedMediaType)
	noImage(send(strings.NewReader("unauthorized"), "wrong-token", "image/png"), http.StatusUnauthorized)
	original := route
	route = "/files/clipboard-image?topic=tpc_no_vm"
	noImage(send(strings.NewReader("no guest"), testToken, "image/png"), http.StatusBadRequest)
	route = original

	// Advertise more bytes than we deliver, then half-close this real HTTP connection.
	dialer := net.Dialer{Timeout: time.Minute}
	conn, err := dialer.DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: image/png\r\nContent-Length: 100\r\n\r\npartial", route, server.Listener.Addr(), testToken); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	noImage(resp, http.StatusBadRequest)
}

// fileURL builds a file route's URL, with the query encoded rather than
// concatenated — a path is exactly the kind of value that breaks a naive one.
func fileURL(route, root, path string, extra ...string) string {
	q := url.Values{"root": {root}, "path": {path}}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}

	return route + "?" + q.Encode()
}

// upload PUTs raw bytes at a file route — the body is the file, not JSON,
// which is why the do helper does not fit.
func upload(t *testing.T, server *httptest.Server, target, content string) *http.Response {
	t.Helper()

	return uploadFrom(t, server, target, strings.NewReader(content))
}

// uploadFrom is upload for a body too big to want in a string.
func uploadFrom(t *testing.T, server *httptest.Server, target string, body io.Reader) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPut, server.URL+target, body,
	)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", target, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	return resp
}

// zeros reads as an endless run of zero bytes, so a test can send more than
// the cap without holding it in memory.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}

	return len(p), nil
}
