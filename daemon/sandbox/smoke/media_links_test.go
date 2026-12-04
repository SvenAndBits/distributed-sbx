//go:build sandboxvm

package smoke

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// Reuse the real guest and linked file fixture from the details proof. The
// hub, authentication and reverse tunnel below are also real.
func stepGuestMediaLinks(t *testing.T, s *smoke, n *node.Node, guestPath, replacement string) {
	db := storetest.Open(t)
	way, err := auth.New(db, auth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	token, err := db.CreateOperatorSession(s.ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.CreateEnrollmentToken(s.ctx, store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)
	hubAPI := &api.API{Store: db, Auth: way, Nodes: registry}
	t.Cleanup(hubAPI.Stop)
	registeredNode := make(chan nodes.Connected, 1)
	enroller := &nodes.Enroller{
		Store: db, Registry: registry, Reports: hubAPI.ReportsForConnection,
		OnConnect: func(connected nodes.Connected, registered <-chan struct{}) <-chan struct{} {
			go func() {
				<-registered
				select {
				case registeredNode <- connected:
				case <-s.ctx.Done():
				}
			}()
			return registered
		},
	}
	mux := http.NewServeMux()
	mux.Handle(nodes.Path, enroller)
	mux.Handle("/", hubAPI.Handler())
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)
	const nodeToken = "guest-media-proof-token"
	nodeHandler := (&httpapi.Server{Node: n, Token: nodeToken}).Handler()
	var pause atomic.Bool
	var gatedChunks atomic.Int32
	second, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pause.Load() && r.URL.Path == "/files/media-content" && gatedChunks.Add(1) == 2 {
			close(second)
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
		}
		nodeHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(target.Close)
	ready := make(chan struct{}, 1)
	link := &hublink.Link{
		Hub: "ws" + strings.TrimPrefix(hub.URL, "http") + nodes.Path, Target: target.Listener.Addr().String(), Token: grant.Token,
		CredentialPath: filepath.Join(t.TempDir(), "credentials.json"), Uplink: &tunnel.Uplink{},
		Describe: protocol.EnrollRequest{Name: "guest media proof", InstanceID: n.InstanceID(), Token: nodeToken, Platform: "linux", Version: "test"},
		Ready: func(context.Context) {
			select {
			case ready <- struct{}{}:
			default:
			}
		},
	}
	life, stop := context.WithCancel(s.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := link.Run(life); err != nil && life.Err() == nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { stop(); <-done })
	select {
	case <-ready:
	case <-s.ctx.Done():
		t.Fatal(s.ctx.Err())
	}
	credentials, err := hublink.LoadCredentials(link.CredentialPath)
	if err != nil || credentials.NodeID == "" {
		t.Fatal("missing enrolled node identity")
	}
	select {
	case connected := <-registeredNode:
		if connected.Record.ID != credentials.NodeID {
			t.Fatal("registered another node")
		}
	case <-s.ctx.Done():
		t.Fatal(s.ctx.Err())
	}
	mint := func(target string, want int) api.MediaLinkResponse {
		t.Helper()
		data, err := json.Marshal(api.MediaLinkRequest{NodeID: credentials.NodeID, Root: "/", Path: target, Topic: smokeTopic, Disposition: "attachment"})
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.NewRequestWithContext(s.ctx, http.MethodPost, hub.URL+"/api/media-links", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		response, err := hub.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != want {
			t.Fatalf("mint: status=%d body=%s", response.StatusCode, body)
		}
		var result api.MediaLinkResponse
		if want == http.StatusCreated {
			if err := json.Unmarshal(body, &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	media := mint(guestPath, http.StatusCreated)
	r, err := http.NewRequestWithContext(s.ctx, http.MethodGet, hub.URL+media.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := hub.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	size, err := io.Copy(hash, response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || size <= files.MaxTransfer {
		t.Fatalf("guest download: size=%d status=%d err=%v", size, response.StatusCode, err)
	}
	stream, err := s.sandbox(t).FS().ReadStream(s.ctx, guestPath)
	if err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.New()
	var wantSize int64
	for {
		chunk, recvErr := stream.Recv(s.ctx)
		if recvErr != nil {
			err = recvErr
			break
		}
		if chunk == nil {
			break
		}
		_, _ = wantHash.Write(chunk)
		wantSize += int64(len(chunk))
	}
	if closeErr := stream.Close(); err == nil {
		err = closeErr
	}
	if err != nil || wantSize != size || !bytes.Equal(wantHash.Sum(nil), hash.Sum(nil)) {
		t.Fatalf("guest bytes mismatch: size=%d want=%d err=%v", size, wantSize, err)
	}
	t.Run("retarget-after-mint", func(t *testing.T) {
		backend := vm.NewFiles(s.sandbox(t))
		pinned, err := backend.PinPath(s.ctx, "/", guestPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := pinned.Close(s.ctx); err != nil {
				t.Error(err)
			}
		}()
		if pinned.ResolvedPath() != guestPath {
			t.Fatalf("opened target = %q", pinned.ResolvedPath())
		}
		readPinned := func() []byte {
			t.Helper()
			reader, err := backend.OpenRange(s.ctx, "/", pinned.DescriptorPath(), 0, 64)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(reader)
			if closeErr := reader.Close(); err == nil {
				err = closeErr
			}
			if err != nil || len(data) != 64 {
				t.Fatalf("pinned bytes: len=%d err=%v", len(data), err)
			}
			return data
		}
		before := readPinned()
		s.must(t, "mv -- "+guestPath+" "+guestPath+".ordinary && ln -s -- "+replacement+" "+guestPath)
		t.Cleanup(func() { s.must(t, "rm -- "+guestPath+" && mv -- "+guestPath+".ordinary "+guestPath) })
		if after := readPinned(); !bytes.Equal(before, after) {
			t.Fatal("opened guest descriptor followed a replacement symlink")
		}
	})
	t.Run("retarget-assembled-chunk", func(t *testing.T) {
		media := mint(guestPath, http.StatusCreated)
		pause.Store(true)
		r, err := http.NewRequestWithContext(s.ctx, http.MethodGet, hub.URL+media.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := hub.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		defer release()
		select {
		case <-second:
		case <-s.ctx.Done():
			t.Fatal(s.ctx.Err())
		}
		s.must(t, "mv -- "+guestPath+" "+guestPath+".ordinary && ln -s -- "+replacement+" "+guestPath)
		t.Cleanup(func() { s.must(t, "rm -- "+guestPath+" && mv -- "+guestPath+".ordinary "+guestPath) })
		release()
		body, err := io.ReadAll(response.Body)
		if err == nil || len(body) != httpapi.FileRangeChunkSize {
			t.Fatalf("retargeted guest assembly: len=%d err=%v", len(body), err)
		}
	})
	t.Run("cancelled-descriptor-owner", func(t *testing.T) {
		backend := vm.NewFiles(s.sandbox(t))
		pinned, err := backend.PinPath(s.ctx, "/", guestPath)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(s.ctx)
		cancel()
		if err := pinned.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.StatRange(s.ctx, "/", pinned.DescriptorPath()); !errors.Is(err, files.ErrNotFound) {
			t.Fatalf("cancelled holder retained its descriptor: %v", err)
		}
	})
}
