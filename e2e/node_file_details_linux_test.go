package e2e_test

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
	"regexp"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The details route crosses hubd and the reverse tunnel to the node API.
// The hubd process is real, and so are the reverse tunnel and the node API on
// a loopback socket; the node runs in this test process, with nodetest's
// sandbox manager and disk-backed guest file backend standing in for the VM
// (topicNode).
func TestNodeFileDetailsThroughHubdAndTunnel(t *testing.T) {
	root := t.TempDir()
	hubBinary := filepath.Join(root, "hubd")
	build(t, "./hubd/cmd/distributed-hubd", hubBinary)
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
	fetch := func(query url.Values) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, hub+"/api/nodes/"+nodeID+"/file-details?"+query.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		if closeErr := response.Body.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body
	}
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 17, 29))); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(root, "image.png")
	if err := os.WriteFile(imagePath, imageBytes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"topic": {topic}, "root": {root}, "path": {imagePath}, "cap": {"1", "2"}}
	status, body := fetch(query)
	var result protocol.NodeFileDetails
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || result.Size != int64(imageBytes.Len()) || result.Details.Image == nil || result.Details.Image.Width != 17 || result.Details.Image.Height != 29 {
		t.Fatalf("image details (caller cap overwritten): status=%d body=%s", status, body)
	}
	if err := os.Truncate(imagePath, 64<<20); err != nil {
		t.Fatal(err)
	}
	status, body = fetch(query)
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || result.Size != 64<<20 || result.Details.Status != protocol.FileDetailsOverCap || result.Details.CapBytes != 32<<20 {
		t.Fatalf("fresh over-cap details: status=%d body=%s", status, body)
	}
}
