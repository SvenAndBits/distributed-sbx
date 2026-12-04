package e2e_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// The hubd process is real, and so are the reverse tunnel and the node API on
// a loopback socket; the node runs in this test process, with nodetest's
// sandbox manager and disk-backed guest file backend standing in for the VM
// (topicNode).
func TestMediaLinkLargeDownloadThroughHubdAndTunnel(t *testing.T) {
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
	mint := func(file string, want int) api.MediaLinkResponse {
		t.Helper()
		body, err := json.Marshal(api.MediaLinkRequest{NodeID: nodeID, Topic: topic, Root: "/", Path: file, Disposition: "attachment"})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, hub+"/api/media-links", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != want {
			t.Fatalf("mint: status=%d body=%s", response.StatusCode, data)
		}
		var link api.MediaLinkResponse
		if want == http.StatusCreated {
			if err := json.Unmarshal(data, &link); err != nil {
				t.Fatal(err)
			}
		}
		return link
	}
	file := filepath.Join(root, "large.bin")
	data := bytes.Repeat([]byte("media chunk continuity fixture!\n"), (34<<20)/31+1)
	if len(data) <= 32<<20 {
		t.Fatal("fixture does not exceed transfer cap")
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256(data)
	link := mint(file, http.StatusCreated)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, hub+link.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	n, copyErr := io.Copy(hash, response.Body)
	_ = response.Body.Close()
	if copyErr != nil || response.StatusCode != http.StatusOK || n != int64(len(data)) || !bytes.Equal(hash.Sum(nil), wantHash[:]) || !strings.HasPrefix(response.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("large download: status=%d bytes=%d err=%v headers=%v", response.StatusCode, n, copyErr, response.Header)
	}
}
