package api_test

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	execution "github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

func mintMedia(t *testing.T, h *hub, request api.MediaLinkRequest) api.MediaLinkResponse {
	t.Helper()
	var link api.MediaLinkResponse
	h.call(http.MethodPost, "/api/media-links", request, http.StatusCreated, &link)
	if !strings.HasPrefix(link.URL, "/media/") || len(strings.TrimPrefix(link.URL, "/media/")) != 64 {
		t.Fatalf("invalid link response: %+v", link)
	}
	return link
}

func mediaGet(t *testing.T, h *hub, target, byteRange, ifRange string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.url+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Range", byteRange)
	request.Header.Set("If-Range", ifRange)
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func mediaBody(t *testing.T, response *http.Response, status int) []byte {
	t.Helper()
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("status=%d want=%d body=%s", response.StatusCode, status, data)
	}
	return data
}

func TestMediaAuthorizationExpiryAndLogout(t *testing.T) {
	h := newHub(t, "")
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	h.clock(now)
	request := mediaTopic(t, h, nil)
	link := mintMedia(t, h, request)
	if !link.ExpiresAt.Equal(now.Add(api.MediaLinkLifetime)) {
		t.Fatal("incorrect expiry")
	}
	response := mediaGet(t, h, link.URL+"?path=another-file", "bytes=2-7", "")
	data := mediaBody(t, response, http.StatusPartialContent)
	if string(data) != "234567" || !strings.HasPrefix(response.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("range: %q %v", data, response.Header)
	}
	for key, want := range map[string]string{"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "Content-Security-Policy": "sandbox; default-src 'none'"} {
		if response.Header.Get(key) != want {
			t.Errorf("%s=%q", key, response.Header.Get(key))
		}
	}
	h.clock(link.ExpiresAt)
	mediaBody(t, mediaGet(t, h, link.URL, "", ""), http.StatusNotFound)
	h.clock(now)
	second := mintMedia(t, h, request)
	if second.URL == link.URL {
		t.Fatal("token reused")
	}
	if err := h.api.Auth.Sessions.Close(t.Context(), h.token); err != nil {
		t.Fatal(err)
	}
	mediaBody(t, mediaGet(t, h, second.URL, "", ""), http.StatusNotFound)
	mediaBody(t, mediaGet(t, h, "/media/unknown", "", ""), http.StatusNotFound)
}

func TestMediaMintRefusesUnsafeInlineAndInvalidRequests(t *testing.T) {
	h := newHub(t, "")
	host := mediaTopic(t, h, nil)
	for i, data := range []string{"<html>script</html>", `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`} {
		file := filepath.Join(host.Root, fmt.Sprintf("unsafe-%d.png", i))
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		link := mintMedia(t, h, api.MediaLinkRequest{NodeID: host.NodeID, Topic: host.Topic, Root: host.Root, Path: file, Disposition: "inline"})
		response := mediaGet(t, h, link.URL, "", "")
		if got := mediaBody(t, response, http.StatusOK); string(got) != data {
			t.Fatal("content changed")
		}
		if response.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(response.Header.Get("Content-Disposition"), "attachment;") {
			t.Fatalf("unsafe inline response: %v", response.Header)
		}
	}
	for _, request := range []api.MediaLinkRequest{
		{Topic: host.Topic, Root: host.Root, Path: host.Path, Disposition: "inline"},
		{NodeID: host.NodeID, Topic: host.Topic, Path: host.Path, Disposition: "inline"},
		{NodeID: host.NodeID, Topic: host.Topic, Root: host.Root, Disposition: "inline"},
		{NodeID: host.NodeID, Root: host.Root, Path: host.Path, Disposition: "inline"},
		{NodeID: host.NodeID, Topic: host.Topic, Root: host.Root, Path: host.Path, Disposition: "unknown"},
	} {
		h.call(http.MethodPost, "/api/media-links", request, http.StatusBadRequest, nil)
	}
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.url+"/api/media-links", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	mediaBody(t, response, http.StatusUnauthorized)
}

func mediaTopic(t *testing.T, h *hub, wrap func(http.Handler) http.Handler) api.MediaLinkRequest {
	t.Helper()
	root := t.TempDir()
	file := filepath.Join(root, "content.bin")
	data := bytes.Repeat([]byte("0123456789abcdef"), (2<<20)/16)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := execution.New(execution.Config{ID: "media-node", Endpoint: "http://127.0.0.1:1", Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	// The file is the topic guest's; the fixture guest serves this machine's disk.
	const topic = "tpc_media"
	if err := nodetest.Use(t.Context(), n, nodetest.ReadySandbox{Topics: []string{topic}, Files: nodetest.DiskFiles{}}); err != nil {
		t.Fatal(err)
	}
	handler := (&httpapi.Server{Node: n, Token: "media-node", Logger: h.api.Logger}).Handler()
	if wrap != nil {
		handler = wrap(handler)
	}
	online := h.online("media node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The fixture's enrollment token is distinct from the server fixture token.
		r.Header.Set("Authorization", "Bearer media-node")
		handler.ServeHTTP(w, r)
	}))
	return api.MediaLinkRequest{NodeID: online.record.ID, Topic: topic, Root: root, Path: file, Disposition: "attachment"}
}

func TestMediaNodeAssemblesRangesAndWhole(t *testing.T) {
	h := newHub(t, "")
	request := mediaTopic(t, h, nil)
	link := mintMedia(t, h, request)
	whole := mediaBody(t, mediaGet(t, h, link.URL, "", ""), http.StatusOK)
	if len(whole) != 2<<20 || !bytes.Equal(whole, bytes.Repeat([]byte("0123456789abcdef"), (2<<20)/16)) {
		t.Fatal("whole content mismatch")
	}
	for _, byteRange := range []string{"bytes=7-1400000", "bytes=7-", "bytes=-1400000", "bytes=7-1400000,1500000-1600000"} {
		response := mediaGet(t, h, link.URL, byteRange, "")
		got := mediaBody(t, response, http.StatusPartialContent)
		var start, end, size int64
		if _, err := fmt.Sscanf(response.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &size); err != nil {
			t.Fatal(err)
		}
		if size != int64(len(whole)) || !bytes.Equal(got, whole[start:end+1]) {
			t.Fatalf("range %s incorrect", byteRange)
		}
	}
	for _, validator := range []string{`"stale"`, `W/"weak"`, "Mon, 09 Nov 2026 12:00:00 GMT"} {
		got := mediaBody(t, mediaGet(t, h, link.URL, "bytes=7-15", validator), http.StatusOK)
		if !bytes.Equal(got, whole) {
			t.Fatal("If-Range fallback mismatch")
		}
	}
	mediaBody(t, mediaGet(t, h, link.URL, "bytes=999999999-", ""), http.StatusRequestedRangeNotSatisfiable)
}

func TestMediaNodeIfRangePrecedesRangeAndEmptyFiles(t *testing.T) {
	h := newHub(t, "")
	request := mediaTopic(t, h, nil)
	link := mintMedia(t, h, request)
	first := mediaGet(t, h, link.URL, "bytes=0-0", "")
	mediaBody(t, first, http.StatusPartialContent)
	etag := first.Header.Get("ETag")
	if etag == "" {
		t.Fatal("real host did not supply validator")
	}
	matching := mediaGet(t, h, link.URL, "bytes=7-1000000", etag)
	got := mediaBody(t, matching, http.StatusPartialContent)
	if len(got) != 1000000-7+1 || matching.Header.Get("Content-Range") != "bytes 7-1000000/2097152" {
		t.Fatal("matching If-Range lost range")
	}
	got = mediaBody(t, mediaGet(t, h, link.URL, "bytes=999999999-", `"stale"`), http.StatusOK)
	if len(got) != 2<<20 {
		t.Fatal("stale If-Range honored unsatisfiable Range")
	}
	mediaBody(t, mediaGet(t, h, link.URL, "bytes=999999999-", etag), http.StatusRequestedRangeNotSatisfiable)
	if err := os.Truncate(request.Path, 0); err != nil {
		t.Fatal(err)
	}
	got = mediaBody(t, mediaGet(t, h, link.URL, "", ""), http.StatusOK)
	if len(got) != 0 {
		t.Fatal("nonempty empty-file response")
	}
	mediaBody(t, mediaGet(t, h, link.URL, "bytes=0-", ""), http.StatusRequestedRangeNotSatisfiable)
}

type mediaNoETagWriter struct{ http.ResponseWriter }

func (w mediaNoETagWriter) WriteHeader(status int) {
	w.Header().Del("ETag")
	w.ResponseWriter.WriteHeader(status)
}

func TestMediaNodeWithoutETagDoesNotAssemble(t *testing.T) {
	h := newHub(t, "")
	var chunks atomic.Int32
	request := mediaTopic(t, h, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/files/media-content" {
				chunks.Add(1)
				next.ServeHTTP(mediaNoETagWriter{w}, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	link := mintMedia(t, h, request)
	response := mediaGet(t, h, link.URL, "bytes=0-", "")
	got := mediaBody(t, response, http.StatusPartialContent)
	if len(got) != httpapi.FileRangeChunkSize || chunks.Load() != 1 || response.Header.Get("ETag") != "" {
		t.Fatal("unvalidated range assembled")
	}
	got = mediaBody(t, mediaGet(t, h, link.URL, "", ""), http.StatusBadGateway)
	if !bytes.Contains(got, []byte("Download failed: the sandbox did not report the file's modification time")) || chunks.Load() != 2 {
		t.Fatalf("whole refusal: %s", got)
	}
}

func TestMediaMutationAbortsWithoutLoggingToken(t *testing.T) {
	h := newHub(t, "")
	second := make(chan struct{})
	mutated := make(chan struct{})
	var calls atomic.Int32
	request := mediaTopic(t, h, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/files/media-content" && calls.Add(1) == 2 {
				close(second)
				select {
				case <-mutated:
				case <-r.Context().Done():
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	link := mintMedia(t, h, request)
	// Capture net/http's own errors as well as the API's structured log.
	server := httptest.NewUnstartedServer(h.api.Handler())
	var serverLogs sink
	server.Config.ErrorLog = log.New(&serverLogs, "", 0)
	server.Start()
	t.Cleanup(server.Close)
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+link.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-second:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if err := os.WriteFile(request.Path, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	close(mutated)
	got, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr == nil || len(got) != httpapi.FileRangeChunkSize {
		t.Fatalf("mutation did not abort: bytes=%d err=%v", len(got), readErr)
	}
	// A failure before headers takes the same nonlogging path.
	if err := os.Remove(request.Path); err != nil {
		t.Fatal(err)
	}
	mediaBody(t, mediaGet(t, h, link.URL, "", ""), http.StatusBadGateway)
	token := strings.TrimPrefix(link.URL, "/media/")
	for _, logs := range []string{h.said.String(), serverLogs.String()} {
		if strings.Contains(logs, token) || strings.Contains(logs, link.URL) {
			t.Fatal("media credential appeared in logs")
		}
	}
}

func TestMediaNodeAbortsOnShortBytesOrUnexpectedStatus(t *testing.T) {
	for _, fault := range []string{"short bytes", "unexpected status", "different validator"} {
		t.Run(fault, func(t *testing.T) {
			h := newHub(t, "")
			var calls atomic.Int32
			request := mediaTopic(t, h, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/files/media-content" || calls.Add(1) != 2 {
						next.ServeHTTP(w, r)
						return
					}
					recorded := httptest.NewRecorder()
					next.ServeHTTP(recorded, r)
					if recorded.Code != http.StatusPartialContent || recorded.Body.Len() != httpapi.FileRangeChunkSize {
						t.Error("fault precondition: real node did not return full chunk")
					}
					for key, values := range recorded.Header() {
						w.Header()[key] = values
					}
					status := recorded.Code
					if fault == "unexpected status" {
						status = http.StatusOK
					}
					if fault == "different validator" {
						w.Header().Set("ETag", `"different"`)
					}
					w.WriteHeader(status)
					data := recorded.Body.Bytes()
					if fault == "short bytes" {
						data = data[:len(data)-1]
					}
					_, _ = w.Write(data)
				})
			})
			link := mintMedia(t, h, request)
			response := mediaGet(t, h, link.URL, "", "")
			got, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil || len(got) != httpapi.FileRangeChunkSize || calls.Load() != 2 {
				t.Fatalf("fault not aborted: len=%d calls=%d err=%v", len(got), calls.Load(), err)
			}
		})
	}
}

func TestMediaNodeHeaderDeadlineDoesNotLimitBody(t *testing.T) {
	h := newHub(t, "")
	headers := make(chan struct{})
	release := make(chan struct{})
	request := mediaTopic(t, h, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/files/media-content" {
				next.ServeHTTP(w, r)
				return
			}
			recorded := httptest.NewRecorder()
			next.ServeHTTP(recorded, r)
			if recorded.Code != http.StatusPartialContent {
				t.Error("real node did not return range")
			}
			for key, values := range recorded.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(recorded.Code)
			w.(http.Flusher).Flush()
			close(headers)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write(recorded.Body.Bytes())
		})
	})
	link := mintMedia(t, h, request)
	const headerDeadline = 50 * time.Millisecond
	h.api.NodeResponseHeaderTimeout = headerDeadline
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-headers:
		case <-t.Context().Done():
			return
		}
		timer := time.NewTimer(2 * headerDeadline)
		defer timer.Stop()
		select {
		case <-timer.C:
			close(release)
		case <-t.Context().Done():
		}
	}()
	response := mediaGet(t, h, link.URL, "bytes=0-15", "")
	got := mediaBody(t, response, http.StatusPartialContent)
	if string(got) != "0123456789abcdef" {
		t.Fatalf("stream truncated: %q", got)
	}
	<-done
}
