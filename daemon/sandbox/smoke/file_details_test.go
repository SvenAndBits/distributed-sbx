//go:build sandboxvm

package smoke

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func stepMissingFileDetails(t *testing.T, s *smoke) {
	const root = "/tmp/missing-details-proof"
	s.must(t, "mkdir "+root+" && touch "+root+"/present && ln -s "+root+"/absent/parent "+root+"/broken-parent")
	backend := vm.NewFiles(s.sandbox(t))
	n := newRestartNode(t, s, s.m)
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := n.ReconcileSandboxes(s.ctx); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer((&httpapi.Server{Node: n, Token: "missing-details-token"}).Handler())
	t.Cleanup(server.Close)
	for _, relative := range []string{"absent", "absent/file.png", "absent/parent/file.png", "broken-parent/file.png"} {
		t.Run(relative, func(t *testing.T) {
			target := root + "/" + relative
			if _, err := backend.ResolvePath(s.ctx, root, target); !errors.Is(err, files.ErrNotFound) {
				t.Fatalf("ResolvePath(%q): %v, want ErrNotFound", target, err)
			}
			query := url.Values{"root": {root}, "path": {target}, "topic": {smokeTopic}, "cap": {"33554432"}}
			req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, server.URL+"/files/details?"+query.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer missing-details-token")
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			if closeErr := resp.Body.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("missing %s: %d %s", target, resp.StatusCode, body)
			}
		})
	}
	if resolved, err := backend.ResolvePath(s.ctx, root, root+"/present"); err != nil || resolved != root+"/present" {
		t.Fatalf("existing path: %q, %v", resolved, err)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()
	if _, err := backend.ResolvePath(ctx, root, root+"/present"); err == nil || errors.Is(err, files.ErrNotFound) {
		t.Fatalf("cancelled guest operation: %v, want an execution error, not ErrNotFound", err)
	}
}

func stepFileDetails(t *testing.T, s *smoke, n *node.Node) {
	// Stream an uncompressed entry into the guest; details must read its index,
	// not attempt a whole-file transfer through the node's 32 MiB read path.
	const guestPath = "/tmp/details-large.zip"
	const payloadSize = files.MaxTransfer + 1
	stream, err := s.sandbox(t).FS().WriteStream(s.ctx, guestPath)
	if err != nil {
		t.Fatal(err)
	}
	large := zip.NewWriter(stream)
	largeEntry, err := large.CreateHeader(&zip.FileHeader{Name: "large.bin", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(largeEntry, bytes.NewReader(make([]byte, payloadSize)), payloadSize); err != nil {
		t.Fatal(err)
	}
	if err := large.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(s.ctx); err != nil {
		t.Fatal(err)
	}
	// The replacement the media steps retarget the linked path to.
	const replacement = "/tmp/details-replacement.bin"
	s.must(t, "printf replacement > "+replacement)
	server := httptest.NewServer((&httpapi.Server{Node: n, Token: "details-proof-token"}).Handler())
	t.Cleanup(server.Close)
	query := url.Values{"root": {"/"}, "path": {guestPath}, "topic": {smokeTopic}, "cap": {"33554432"}}
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, server.URL+"/files/details?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer details-proof-token")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	var result protocol.NodeFileDetails
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || result.Size <= files.MaxTransfer || result.Details.Archive == nil || len(result.Details.Archive.Entries) != 1 || result.Details.Archive.Entries[0].Name != "large.bin" || result.Details.Archive.TotalSize != payloadSize {
		t.Fatalf("large guest ZIP: %d %s", resp.StatusCode, body)
	}
	t.Run("media-links", func(t *testing.T) {
		stepGuestMediaLinks(t, s, n, guestPath, replacement)
	})
}
