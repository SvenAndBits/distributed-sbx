package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// MediaLinkLifetime bounds bearer URLs independently of the minting login.
const MediaLinkLifetime = 5 * time.Minute

// mediaNodeChunkSize matches the node's bounded range transport. Keeping only
// one chunk in memory also bounds the hub's buffering for a paused player.
const mediaNodeChunkSize int64 = 512 << 10

// mediaTokenBytes gives every bearer URL 256 bits of cryptographic entropy.
const mediaTokenBytes = 32

// MediaLinkRequest selects exactly one file of one topic on a node.
type MediaLinkRequest struct {
	NodeID      string `json:"nodeId"`
	Topic       string `json:"topic"`
	Root        string `json:"root,omitempty"`
	Path        string `json:"path"`
	Disposition string `json:"disposition"`
}

type MediaLinkResponse struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type mediaLink struct {
	MediaLinkRequest
	session     string
	expires     time.Time
	contentType string
	name        string
}

// mintMediaLink resolves details before granting access: only a file the
// node's details route reads is linked, and its kind and format decide the
// content type.
func (a *API) mintMediaLink(w http.ResponseWriter, r *http.Request) {
	var request MediaLinkRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&request)
	if err == nil {
		err = decoder.Decode(new(json.RawMessage))
		if errors.Is(err, io.EOF) {
			err = nil
		} else if err == nil {
			err = fmt.Errorf("multiple JSON values")
		}
	}
	// Caller validation: one explicit target and one supported disposition only.
	if err != nil || request.NodeID == "" ||
		(request.Disposition != "inline" && request.Disposition != "attachment") ||
		request.Root == "" || request.Path == "" || request.Topic == "" {
		mediaProblem(w, http.StatusBadRequest, "Media link requires one file and an inline or attachment disposition")
		return
	}
	link := mediaLink{MediaLinkRequest: request, session: auth.Presented(r), contentType: "application/octet-stream", name: path.Base(request.Path)}
	capBytes, err := a.Store.PreviewCap(r.Context())
	if err != nil {
		mediaProblem(w, http.StatusInternalServerError, "Could not read preview cap")
		return
	}
	query := link.nodeQuery()
	query.Set("cap", strconv.FormatInt(capBytes, 10))
	answer, cancel, err := a.mediaNodeRequest(r.Context(), link.NodeID, "details", query, "", "")
	if err != nil {
		mediaProblem(w, http.StatusBadGateway, "Could not read file details")
		return
	}
	defer cancel()
	defer func() { _ = answer.Body.Close() }()
	var result protocol.NodeFileDetails
	// Caller validation: only successful, typed node details authorize a file.
	if answer.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(answer.Body, upstreamMaxBytes)).Decode(&result) != nil {
		mediaProblem(w, http.StatusBadRequest, "File is not available for media links")
		return
	}
	details := result.Details
	if allowed := inlineContentType(string(details.Kind), details.Format); allowed != "" {
		link.contentType = allowed
	} else {
		// Caller validation: unallowlisted formats must never execute on this origin.
		link.Disposition = "attachment"
	}
	tokenBytes := make([]byte, mediaTokenBytes)
	if _, err := rand.Read(tokenBytes); err != nil {
		mediaProblem(w, http.StatusInternalServerError, "Could not create media link")
		return
	}
	token := hex.EncodeToString(tokenBytes)
	link.expires = a.now().Add(MediaLinkLifetime)
	a.mediaMu.Lock()
	if a.mediaLinks == nil {
		a.mediaLinks = make(map[string]mediaLink)
	}
	for key, existing := range a.mediaLinks {
		if !a.now().Before(existing.expires) {
			delete(a.mediaLinks, key)
		}
	}
	a.mediaLinks[token] = link
	a.mediaMu.Unlock()
	auth.WriteJSON(w, http.StatusCreated, MediaLinkResponse{URL: "/media/" + token, ExpiresAt: link.expires})
}

func mediaProblem(w http.ResponseWriter, status int, message string) {
	auth.WriteJSON(w, status, auth.Problem{Error: message})
}

// serveMedia deliberately never logs errors or request URLs. ErrAbortHandler
// suppresses net/http's panic logging as well as terminating partial bodies.
func (a *API) serveMedia(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	a.mediaMu.Lock()
	link, ok := a.mediaLinks[r.PathValue("token")]
	a.mediaMu.Unlock()
	// Credential validation: expiry and the original login are checked on every read.
	if !ok || !a.now().Before(link.expires) || !a.Auth.Sessions.Valid(r.Context(), link.session) {
		mediaProblem(w, http.StatusNotFound, "Media link is not available")
		return
	}
	w.Header().Set("Content-Type", link.contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(link.Disposition, map[string]string{"filename": link.name}))
	a.serveNodeMedia(w, r, link)
}

func (link mediaLink) nodeQuery() url.Values {
	return url.Values{"root": {link.Root}, "path": {link.Path}, "topic": {link.Topic}}
}

// mediaNodeRequest applies only a response-header deadline. Its errors remain
// private: HTTP errors may embed the upstream URL and its file path.
func (a *API) mediaNodeRequest(ctx context.Context, id, route string, query url.Values, byteRange, validator string) (*http.Response, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(ctx)
	node, ok := a.Nodes.Get(id)
	if !ok {
		cancel()
		return nil, nil, fmt.Errorf("node is not connected")
	}
	target, err := url.Parse(node.BaseURL)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("parse node address: %w", err)
	}
	target.Path, target.RawQuery = "/files/"+route, query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("create node request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+node.Token)
	request.Header.Set("Range", byteRange)
	request.Header.Set("If-Range", validator)
	deadline := a.NodeResponseHeaderTimeout
	// Startup default: only the wait for headers is limited, never the body.
	if deadline == 0 {
		deadline = upstreamTimeout
	}
	timer := time.AfterFunc(deadline, cancel)
	answer, err := nodes.HTTPClient(a.Client).Do(request)
	timer.Stop()
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("request node file: %w", err)
	}
	return answer, cancel, nil
}

type mediaChunk struct {
	data              []byte
	header            http.Header
	start, end, total int64
}

func (a *API) readMediaChunk(ctx context.Context, link mediaLink, byteRange, validator string) (mediaChunk, int, error) {
	answer, cancel, err := a.mediaNodeRequest(ctx, link.NodeID, "media-content", link.nodeQuery(), byteRange, validator)
	if err != nil {
		return mediaChunk{}, http.StatusBadGateway, err
	}
	defer cancel()
	defer func() { _ = answer.Body.Close() }()
	chunk := mediaChunk{header: answer.Header}
	if answer.StatusCode != http.StatusPartialContent {
		return chunk, answer.StatusCode, fmt.Errorf("node did not return a range")
	}
	var trailing string
	n, _ := fmt.Sscanf(answer.Header.Get("Content-Range"), "bytes %d-%d/%d%s", &chunk.start, &chunk.end, &chunk.total, &trailing)
	// Protocol integrity: each successful response is exactly one bounded range.
	if n != 3 || chunk.start < 0 || chunk.end < chunk.start || chunk.end >= chunk.total || chunk.end-chunk.start+1 > mediaNodeChunkSize {
		return chunk, http.StatusBadGateway, fmt.Errorf("invalid node range")
	}
	chunk.data, err = io.ReadAll(io.LimitReader(answer.Body, mediaNodeChunkSize+1))
	if err != nil || int64(len(chunk.data)) != chunk.end-chunk.start+1 || answer.ContentLength != int64(len(chunk.data)) {
		return chunk, http.StatusBadGateway, fmt.Errorf("incomplete node range")
	}
	// Version integrity: subsequent chunks must still have the first strong ETag.
	if validator != "" && answer.Header.Get("ETag") != validator {
		return chunk, http.StatusBadGateway, fmt.Errorf("file changed")
	}
	return chunk, http.StatusPartialContent, nil
}

func strongMediaETag(value string) bool {
	return len(value) >= 2 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) && !strings.ContainsAny(value[1:len(value)-1], "\"\r\n")
}

func (a *API) serveNodeMedia(w http.ResponseWriter, r *http.Request, link mediaLink) {
	byteRange := r.Header.Get("Range")
	whole := byteRange == ""
	initialRange := byteRange
	requestedValidator := r.Header.Get("If-Range")
	// RFC If-Range is evaluated before Range, including an unsatisfiable Range.
	// Read a snapshot's first chunk before deciding whether to honor that range.
	if whole || requestedValidator != "" {
		initialRange = "bytes=0-"
	}
	chunk, status, err := a.readMediaChunk(r.Context(), link, initialRange, "")
	if !whole && requestedValidator != "" {
		// HTTP dates cannot strongly identify a nanosecond node snapshot, and
		// weak/mismatched validators require a whole response, as on the node.
		if err == nil && strongMediaETag(requestedValidator) && requestedValidator == chunk.header.Get("ETag") {
			chunk, status, err = a.readMediaChunk(r.Context(), link, byteRange, requestedValidator)
		} else {
			whole = true
		}
	}
	if err != nil {
		if status == http.StatusRequestedRangeNotSatisfiable {
			w.Header().Set("Content-Range", chunk.header.Get("Content-Range"))
			w.Header().Set("Accept-Ranges", "bytes")
			// Empty files require no assembly or version pinning.
			if whole && chunk.header.Get("Content-Range") == "bytes */0" {
				w.Header().Set("Content-Length", "0")
				w.WriteHeader(http.StatusOK)
				return
			}
			mediaProblem(w, status, "Range is outside the file")
		} else {
			mediaProblem(w, http.StatusBadGateway, "Could not read file")
		}
		return
	}
	validator := chunk.header.Get("ETag")
	// Version integrity: missing/weak validators cannot pin assembled downloads.
	if !strongMediaETag(validator) {
		if whole {
			mediaProblem(w, http.StatusBadGateway, "Download failed: the sandbox did not report the file's modification time")
			return
		}
		for _, key := range []string{"Content-Range", "Last-Modified"} {
			if value := chunk.header.Get(key); value != "" {
				w.Header().Set(key, value)
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk.data)))
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusPartialContent)
		if _, err := w.Write(chunk.data); err != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}
	end := chunk.total - 1
	if !whole {
		// The first chunk resolves suffix and open-ended ranges. An explicit end
		// remains a client bound rather than the node's per-response chunk bound.
		first, _, _ := strings.Cut(strings.TrimPrefix(byteRange, "bytes="), ",")
		startText, endText, _ := strings.Cut(strings.TrimSpace(first), "-")
		if startText != "" && endText != "" {
			last, parseErr := strconv.ParseInt(endText, 10, 64)
			if parseErr != nil {
				mediaProblem(w, http.StatusRequestedRangeNotSatisfiable, "Invalid range")
				return
			}
			end = min(last, end)
		}
	}
	total, start := chunk.total, chunk.start
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("ETag", validator)
	if modified := chunk.header.Get("Last-Modified"); modified != "" {
		w.Header().Set("Last-Modified", modified)
	}
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if whole {
		w.WriteHeader(http.StatusOK)
	} else {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
	}
	for {
		if _, err := w.Write(chunk.data); err != nil {
			panic(http.ErrAbortHandler)
		}
		if chunk.end == end {
			return
		}
		next := chunk.end + 1
		chunk, _, err = a.readMediaChunk(r.Context(), link, fmt.Sprintf("bytes=%d-%d", next, end), validator)
		// Version/protocol integrity: never append a new snapshot, a short chunk,
		// or bytes outside the requested range to an already-started response.
		if err != nil || chunk.start != next || chunk.end > end || chunk.total != total {
			panic(http.ErrAbortHandler)
		}
	}
}
