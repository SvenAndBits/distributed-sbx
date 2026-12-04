package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
)

// The file routes are the hub's file browser: one directory, one file, one
// upload or one delete per request, every one confined to a root the hub
// names — the selected topic's checkout, in practice. Which root
// is a fact about what the operator is looking at, and only the hub has it;
// this daemon checks the confinement rather than choosing the root.
//
// `topic` names the topic whose workspace is being browsed and is required on
// every request. The topic is answered from its VM — those files are the
// guest's, not this machine's. The routing is the node's (TopicFiles); these
// handlers only ask which guest a request lands on.
//
// They answer errors as JSON like every other route here, except for a served
// file's body, which is the raw bytes with a sniffed content type.

// listFiles answers one directory. GET /files?root=&path=&topic=
func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}

	list, err := guest.List(r.Context(), root, path)
	if err != nil {
		s.failFrom(w, err)
		return
	}

	s.respond(w, http.StatusOK, list)
}

// readFile serves a file's raw bytes. GET /files/content?root=&path=&topic=
//
// The working copy, as it is on the machine right now; headFile below is the
// same file as it was committed.
//
// Without a range, GET and HEAD capture a bounded copy from one open and hash
// those exact bytes before sending headers. Hashing and then reopening the path could
// attach another version's ETag to the body during a concurrent write.
// GET Range serves only its first range, bounded to FileRangeChunkSize, with
// stat-based ETag and Last-Modified. A stale or date If-Range falls back to the capped
// whole-file read (and its SHA-256 ETag), not a partial new version.
func (s *Server) readFile(w http.ResponseWriter, r *http.Request) {
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
		ctx := r.Context()
		info, err := guest.StatRange(ctx, root, path)
		if err != nil {
			s.failFrom(w, err)
			return
		}
		if s.serveFileRange(w, r, info, path, func(offset, length int64) (io.ReadCloser, error) {
			return guest.OpenRange(ctx, root, path, offset, length)
		}, func() (files.RangeInfo, error) {
			// The SDK has no descriptor stat; compare guest metadata before and
			// after the bounded read rather than claiming an unchecked snapshot.
			return guest.StatRange(ctx, root, path)
		}) {
			return
		}
	}
	f, _, err := guest.Open(r.Context(), root, path)
	if err != nil {
		s.failFrom(w, err)
		return
	}

	content, err := files.ReadContent(f)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		s.failFrom(w, fmt.Errorf("read %q: %w", path, err))
		return
	}
	s.serveBytes(w, io.NopCloser(bytes.NewReader(content)), int64(len(content)), path,
		files.ContentToken(content))
}

// headFile serves a file's content as it is committed at HEAD.
// GET /files/head?root=&path=&topic=
//
// What the file tab's Changes face diffs the working copy against, and the
// only git this daemon serves: reading a commit, never writing one.
//
// The path is confined to root like every other file route and then read out
// of the work tree it sits in rather than out of root — a browser rooted in a
// subdirectory of a checkout still asks git about the whole repository,
// because that is where the committed bytes are. The type is sniffed and the
// transfer capped exactly as the working copy's are, so the two faces of one
// file arrive the same way.
//
// 404 for every way there is nothing committed to answer with, with the
// sentence saying which: a directory in no repository at all, a file git has
// never been told about, one added to the index but not yet committed, and a
// repository with no commits yet — HEAD resolves to nothing there, so every
// file in it is untracked at HEAD. The pane shows the sentence, because
// "there is nothing committed to compare with" is one answer to the operator
// however it came about.
func (s *Server) headFile(w http.ResponseWriter, r *http.Request) {
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}

	f, size, err := guest.Head(r.Context(), root, path)
	if err != nil {
		s.failFrom(w, err)
		return
	}

	// No etag: nothing is ever written back to a commit, so there is no
	// version here for a precondition to name.
	s.serveBytes(w, f, size, path, "")
}

// serveBytes is the body both content routes answer with, and closes the
// reader it was handed.
//
// The type is sniffed from the first bytes rather than guessed from the name:
// the files an agent leaves behind are named by habit, not by contract. The
// length is the caller's, said up front, because both backends know it before
// the first byte moves.
//
// An etag, where the caller has one, is set here rather than by the caller
// and after the first read rather than before it: the read can still fail,
// and a failure answered as JSON must not go out wearing the version of a
// body it did not carry.
func (s *Server) serveBytes(
	w http.ResponseWriter, f io.ReadCloser, size int64, path, etag string,
) {
	defer func() { _ = f.Close() }()

	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		s.failFrom(w, fmt.Errorf("read %q: %w", path, err))
		return
	}
	head = head[:n]

	w.Header().Set("Content-Type", http.DetectContentType(head))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if etag != "" {
		// Strong: it names these exact bytes, not an equivalent rendering of
		// them. There is no transformation between the file and this body.
		w.Header().Set("ETag", quotedToken(etag))
	}
	w.WriteHeader(http.StatusOK)

	if _, err := io.Copy(w, io.MultiReader(bytes.NewReader(head), f)); err != nil {
		// The status line is on the wire; all that is left is to say so here.
		s.log().Debug("serving a file failed mid-body", "path", path, "err", err)
	}
}

// writeFile lands the request body as a file.
// PUT /files?root=&path=&overwrite=&etag=&topic=
//
// 409 without overwrite when the file exists, so a drag-and-drop can ask
// before it replaces something.
//
// etag is the save's precondition: the version token the read answered, and
// the version this write means to replace. Anything else at the path now — a
// different token, or nothing at all — is 412 with the current token named in
// the body, so the hub can offer to reload what is there instead of throwing
// it away. It stands in for overwrite rather than being added to it: naming
// the version you are replacing says more than agreeing to replace whatever
// is there, and a request carrying both gets the precondition — overwrite
// cannot talk a stale save through. A path that is a symlink is refused with
// a 400 naming its target, because a save replaces the name and would take
// the link with it. A request without an etag behaves exactly as it did
// before there was one, which is what an upload sends.
//
// A query parameter and not If-Match because no request header survives the
// hub's proxy — see forwardToNode in hubd/api/proxy.go — and the browser
// never talks to this daemon directly.
//
// A write that lands answers the SHA-256 of the uploaded bytes in its ETag,
// without rereading a competing writer's destination.
func (s *Server) writeFile(w http.ResponseWriter, r *http.Request) {
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}
	overwrite, err := boolArg(r.URL.Query(), "overwrite")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	// The header's quotes are stripped rather than required: the hub hands
	// back what the ETag header gave it, and a client that unwrapped the
	// token first means the same thing.
	etag := strings.Trim(r.URL.Query().Get("etag"), `"`)

	// The 64KiB JSON bound has no business here — this body is the file — but
	// an unbounded one would be a way to fill the disk by mistake, which is
	// the accident this whole surface exists to not have.
	body := http.MaxBytesReader(w, r.Body, files.MaxTransfer)

	written, err := guest.Write(r.Context(), root, path, body, overwrite, etag)
	if err != nil {
		s.failFrom(w, err)
		return
	}

	w.Header().Set("ETag", quotedToken(written))
	w.WriteHeader(http.StatusNoContent)
}

// writeClipboardImage creates a private /tmp copy in the named topic's guest.
// POST /files/clipboard-image?topic= takes binary image bytes.
func (s *Server) writeClipboardImage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	topic := q.Get("topic")
	// A clipboard upload lands in one topic's guest; never on this host.
	if topic == "" {
		s.fail(w, http.StatusBadRequest, errors.New("topic is required"))
		return
	}
	contentType, _, mimeErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	ext := map[string]string{
		"image/png":  ".png",
		"image/jpeg": ".jpg",
		"image/gif":  ".gif",
		"image/webp": ".webp",
	}[contentType]
	// Only the image formats the hub offers to the TUI may select an extension.
	if mimeErr != nil || ext == "" {
		s.fail(w, http.StatusUnsupportedMediaType, errors.New("clipboard image must be PNG, JPEG, GIF or WebP"))
		return
	}

	// Verify the whole bounded body before reserving any file, even in a guest.
	content, err := files.ReadContent(http.MaxBytesReader(w, r.Body, files.MaxTransfer))
	if errors.Is(err, io.ErrUnexpectedEOF) {
		// A caller that sent an incomplete image must not reach the writer.
		s.fail(w, http.StatusBadRequest, errors.New("clipboard image upload ended before the body was complete"))
		return
	}
	if err != nil {
		s.failFrom(w, err)
		return
	}
	path, err := s.Node.WriteClipboardImage(r.Context(), topic, ext, content)
	if err != nil {
		s.failFrom(w, err)
		return
	}
	s.respond(w, http.StatusCreated, struct {
		Path string `json:"path"`
	}{Path: path})
}

// quotedToken spells a version token the way an ETag header carries one. The
// same spelling goes in a 412's body, so a client hands back whichever it
// read without unwrapping either.
func quotedToken(token string) string {
	if token == "" {
		return ""
	}

	return `"` + token + `"`
}

// deleteFile removes a file, an empty directory, or — with recursive=true — a
// tree. DELETE /files?root=&path=&recursive=&topic=
func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}
	recursive, err := boolArg(r.URL.Query(), "recursive")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}

	if err := guest.Delete(r.Context(), root, path, recursive); err != nil {
		s.failFrom(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// moveFile renames a file or a directory, or moves it into another directory
// under the same root.
// POST /files/move?root=&path=&to=&overwrite=&topic=
//
// Both path and to are absolute and both are confined to root, so a move
// never leaves the tree the browser is rooted in. 409 without overwrite when
// something is already at to, so a drag onto an occupied name can ask before
// it replaces anything — and overwrite replaces a file and only a file: a
// directory already at to is 409 whatever it says, empty or not. Nothing is
// answered but the status: 204.
func (s *Server) moveFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	to := q.Get("to")
	if to == "" {
		s.fail(w, http.StatusBadRequest, errors.New("to is required, as an absolute path"))
		return
	}
	overwrite, err := boolArg(q, "overwrite")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}

	guest, root, path, to, ok := s.moveArgs(w, r, to)
	if !ok {
		return
	}

	if err := guest.Move(r.Context(), root, path, to, overwrite); err != nil {
		s.failFrom(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// createEntry creates an empty file, or a folder with dir=true, and missing
// parents. POST /files/create?root=&path=&dir=&topic=
// The final name must be unused (409). Parents made before a failure remain.
// It answers 204 only after creation completes.
func (s *Server) createEntry(w http.ResponseWriter, r *http.Request) {
	// The caller's raw path must be checked before sandbox routing cleans and
	// rehomes it; otherwise a guest request could hide traversal components.
	if _, err := files.CreationRelative(r.URL.Query().Get("root"), r.URL.Query().Get("path")); err != nil {
		s.failFrom(w, err)
		return
	}
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}
	dir, err := boolArg(r.URL.Query(), "dir")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	if err := guest.Create(r.Context(), root, path, dir); err != nil {
		s.failFrom(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fileArgs reads the parameters every file route takes — the root the
// operation is confined to and the path inside it, both absolute, and the
// topic — and asks the node for the topic VM's backend, with root and path
// re-aimed into it.
func (s *Server) fileArgs(
	w http.ResponseWriter, r *http.Request,
) (guest node.GuestFiles, root, path string, ok bool) {
	root, path, topic, ok := s.fileTarget(w, r)
	if !ok {
		return nil, "", "", false
	}

	guest, root, path, err := s.Node.TopicFiles(topic, root, path)
	if err != nil {
		s.failFrom(w, err)
		return nil, "", "", false
	}

	return guest, root, path, true
}

// moveArgs is fileArgs for the one route with two paths in it: root, path and
// the destination all come back aimed at the guest. The destination goes
// through the same re-aim as its path — the guest must never be handed one
// guest path and one host path — which is why the node answers all three
// together rather than being asked twice.
func (s *Server) moveArgs(
	w http.ResponseWriter, r *http.Request, to string,
) (guest node.GuestFiles, root, path, dest string, ok bool) {
	root, path, topic, ok := s.fileTarget(w, r)
	if !ok {
		return nil, "", "", "", false
	}

	guest, root, path, to, err := s.Node.TopicFilesMove(topic, root, path, to)
	if err != nil {
		s.failFrom(w, err)
		return nil, "", "", "", false
	}

	return guest, root, path, to, true
}

// fileTarget is the half both argument readers share: the root and the path
// every file route takes, both absolute and both required, and the topic the
// hub names on every request. A topic whose VM this node cannot hand over —
// not ready, or no preparation record left at all — is refused by the node;
// nothing falls through to this machine's files.
func (s *Server) fileTarget(
	w http.ResponseWriter, r *http.Request,
) (root, path, topic string, ok bool) {
	q := r.URL.Query()
	root, path, topic = q.Get("root"), q.Get("path"), q.Get("topic")
	if root == "" || path == "" {
		s.fail(w, http.StatusBadRequest,
			errors.New("root and path are both required, as absolute paths"))

		return "", "", "", false
	}
	if topic == "" {
		s.fail(w, http.StatusBadRequest, errors.New("topic is required"))

		return "", "", "", false
	}

	return root, path, topic, true
}

// boolArg reads an optional boolean query parameter. Absent is false;
// anything present has to actually be a boolean, so overwrite=yes fails
// loudly instead of quietly not overwriting.
func boolArg(q url.Values, name string) (bool, error) {
	raw := q.Get(name)
	if raw == "" {
		return false, nil
	}

	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean, not %q", name, raw)
	}

	return value, nil
}
