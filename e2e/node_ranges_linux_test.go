package e2e_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// Ranges cross both HTTP boundaries and the reverse tunnel. Guest offset reads
// in a real VM have their own sandbox proof.
// The hubd process is real, and so are the reverse tunnel and the node API on
// a loopback socket; the node runs in this test process, with nodetest's
// sandbox manager and disk-backed guest file backend standing in for the VM
// (topicNode).
func TestNodeFileRangesThroughHubdAndTunnel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	hubBinary := filepath.Join(root, "hubd")
	build(t, "./hubd/cmd/distributed-hubd", hubBinary)
	const chunkSize = 512 << 10 // The node's bounded range, below the tunnel backlog.
	payload := make([]byte, chunkSize)
	for i := range payload {
		payload[i] = byte(i*31 + i>>11)
	}
	filePath := filepath.Join(root, "large.bin")
	file, err := os.Create(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(payload); err != nil {
		t.Fatal(err)
	}
	const fileSize = files.MaxTransfer + 1
	if err := file.Truncate(fileSize); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	database, dekPath := storetest.New(t), filepath.Join(root, "hub-dek")
	if err := os.WriteFile(dekPath, bytes.Repeat([]byte{0x42}, crypt.DEKSize), 0o600); err != nil {
		t.Fatal(err)
	}
	db := database.Open(t)
	token, err := db.CreateOperatorSession(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	serve, hubEnv := hubdServe(database, "--addr", "127.0.0.1:0", "--dek-file", dekPath)
	hub, _, hubOutput := daemonWithOutput(t, root, hubBinary, regexp.MustCompile(`hub .* serving on (http://\S+)`), hubEnv, serve...)
	nodeID, topic := topicNode(t, hub, grant.Token, root, hubOutput)
	client := &http.Client{Transport: &http.Transport{}, Timeout: patience}
	t.Cleanup(client.CloseIdleConnections)
	target := hub + "/api/nodes/" + nodeID + "/files/content?" + url.Values{"topic": {topic}, "root": {root}, "path": {filePath}}.Encode()
	fetch := func(interval, etag string) *http.Response {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Range", interval)
		if etag != "" {
			request.Header.Set("If-Range", etag)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		if response.StatusCode != http.StatusPartialContent {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("range %s: status = %d, body = %s", interval, response.StatusCode, body)
		}
		if response.Header.Get("Accept-Ranges") != "bytes" || response.Header.Get("Last-Modified") == "" {
			t.Fatalf("missing range metadata: %v", response.Header)
		}
		if response.Header.Get("Content-Disposition") != "attachment" || response.Header.Get("Content-Security-Policy") != "sandbox; default-src 'none'" || response.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("unsafe file response: %v", response.Header)
		}
		return response
	}
	first := fetch("bytes=123-456", "")
	if want := fmt.Sprintf("bytes 123-456/%d", fileSize); first.Header.Get("Content-Range") != want {
		t.Fatalf("Content-Range = %q, want %q", first.Header.Get("Content-Range"), want)
	}
	body, err := io.ReadAll(first.Body)
	if err != nil || !bytes.Equal(body, payload[123:457]) {
		t.Fatalf("explicit range: %d bytes, error = %v", len(body), err)
	}
	etag := first.Header.Get("ETag")
	if etag == "" || strings.HasPrefix(etag, "W/") {
		t.Fatalf("range has no strong validator: %q", etag)
	}
	paused := fetch("bytes=0-", etag)
	if want := fmt.Sprintf("bytes 0-%d/%d", chunkSize-1, fileSize); paused.Header.Get("Content-Range") != want {
		t.Fatalf("open range = %q, want %q", paused.Header.Get("Content-Range"), want)
	}
	if paused.ContentLength != chunkSize || paused.Header.Get("ETag") != etag {
		t.Fatalf("open range lost its bound or validator: %v", paused.Header)
	}
	initial := make([]byte, 1)
	if _, err := io.ReadFull(paused.Body, initial); err != nil || initial[0] != payload[0] {
		t.Fatalf("first byte = %v, error = %v", initial, err)
	}
	// Deliberately stop reading longer than tunnel/client.go's five-second stall
	// interval. This timer measures the pause; daemon readiness uses log barriers.
	const pausedDuration = 6 * time.Second
	timer := time.NewTimer(pausedDuration)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	rest, err := io.ReadAll(paused.Body)
	if err != nil || !bytes.Equal(rest, payload[1:]) {
		t.Fatalf("paused range was reset or truncated: %d bytes, error = %v", len(rest), err)
	}
}
