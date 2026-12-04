package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// These tests run a real HTTP server, a real WebSocket client and a real
// process on a real PTY. The whole point of this layer is that those pieces fit
// together, which a mock cannot demonstrate.

const testTimeout = 10 * time.Second

// attached starts a session running argv and returns a WebSocket connected to
// its attach handler.
func attached(t *testing.T, argv ...string) (*pty.Process, *websocket.Conn) {
	t.Helper()

	sess, err := pty.Start(pty.Spec{Argv: argv, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	return sess, attachTo(t, sess, 80, 24)
}

func attachTo(t *testing.T, sess *pty.Process, cols, rows int) *websocket.Conn {
	t.Helper()

	server := httptest.NewServer(&httpapi.AttachHandler{Process: sess})
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	writeJSON(t, conn, protocol.ResizeFrame{Type: protocol.FrameResize, Cols: cols, Rows: rows})

	return conn
}

// awaitSnapshot waits until a second client is actually attached, and throws
// the snapshot away.
//
// A dial returns when the upgrade is answered, before the handler has applied
// the client's initial size, taken its snapshot and subscribed. A test that
// starts talking at that point is racing the goroutine it depends on.
//
// The snapshot is the handler's first frame, so receiving the complete opening
// handshake is the one thing from out here that proves attachment.
func awaitSnapshot(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	readSnapshot(t, conn)
}

// readSnapshot reads and returns the snapshot from the opening handshake.
func readSnapshot(t *testing.T, conn *websocket.Conn) protocol.SnapshotFrame {
	t.Helper()
	snapshot, _ := readOpening(t, conn)
	return snapshot
}

// readOpening reads the snapshot and ordered resize every attach begins with.
func readOpening(t *testing.T, conn *websocket.Conn) (protocol.SnapshotFrame, protocol.ResizeFrame) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	kind, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read snapshot frame: %v", err)
	}
	if kind != websocket.MessageText {
		t.Fatalf("first message was binary (%q), want the snapshot frame", data)
	}

	var frame protocol.SnapshotFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("decode snapshot frame %s: %v", data, err)
	}
	if frame.Type != protocol.FrameSnapshot {
		t.Fatalf("first frame type = %q, want %q", frame.Type, protocol.FrameSnapshot)
	}
	return frame, readResize(t, conn)
}

func readResize(t *testing.T, conn *websocket.Conn) protocol.ResizeFrame {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	kind, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read resize frame: %v", err)
	}
	if kind != websocket.MessageText {
		t.Fatalf("resize message was binary: %q", data)
	}

	var frame protocol.ResizeFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("decode resize frame %s: %v", data, err)
	}
	if frame.Type != protocol.FrameResize {
		t.Fatalf("second frame type = %q, want %q", frame.Type, protocol.FrameResize)
	}
	return frame
}

// readUntil accumulates binary output until want appears. A snapshot frame is
// skipped; an exit frame means the stream ended early and fails the test.
func readUntil(t *testing.T, conn *websocket.Conn, want string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	var seen strings.Builder

	for !strings.Contains(seen.String(), want) {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read while waiting for %q: %v (saw %q)", want, err, seen.String())
		}
		if kind == websocket.MessageText {
			if kind := frameType(t, data); kind == protocol.FrameSnapshot || kind == protocol.FrameResize {
				continue
			}
			t.Fatalf("stream ended while waiting for %q: %s (saw %q)", want, data, seen.String())
		}
		seen.Write(data)
	}

	return seen.String()
}

// frameType reads the discriminator off a control frame.
func frameType(t *testing.T, data []byte) protocol.FrameType {
	t.Helper()

	var probe struct {
		Type protocol.FrameType `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		t.Fatalf("decode control frame %s: %v", data, err)
	}

	return probe.Type
}

// readExitFrame drains output until the exit control frame arrives.
func readExitFrame(t *testing.T, conn *websocket.Conn) protocol.ExitFrame {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read waiting for exit frame: %v", err)
		}
		if kind != websocket.MessageText || frameType(t, data) != protocol.FrameExit {
			continue
		}

		var frame protocol.ExitFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatalf("decode exit frame %s: %v", data, err)
		}

		return frame
	}
}

func writeJSON(t *testing.T, conn *websocket.Conn, frame any) {
	t.Helper()

	encoded, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode frame: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

func TestInitialResizeFollowsTheSnapshot(t *testing.T) {
	sess, err := pty.Start(pty.Spec{Argv: []string{"cat"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	conn := attachTo(t, sess, 30, 10)
	snapshot, resize := readOpening(t, conn)

	if snapshot.Cols != 80 || snapshot.Rows != 24 {
		t.Fatalf("snapshot size = %dx%d, want the original 80x24", snapshot.Cols, snapshot.Rows)
	}
	if resize.Cols != 30 || resize.Rows != 10 {
		t.Fatalf("resize acknowledgement = %dx%d, want 30x10", resize.Cols, resize.Rows)
	}
	cols, rows := sess.Size()
	if cols != 30 || rows != 10 {
		t.Fatalf("process size = %dx%d, want 30x10", cols, rows)
	}
}

func TestBinaryMessagesCarryInputAndOutput(t *testing.T) {
	_, conn := attached(t, "cat")

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	if err := conn.Write(ctx, websocket.MessageBinary, []byte("hello\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}

	// PTY echo plus cat's own copy.
	readUntil(t, conn, "hello\r\nhello\r\n")
}

func TestAPasteBiggerThanTheLibraryDefaultIsAccepted(t *testing.T) {
	_, conn := attached(t, "cat")
	awaitSnapshot(t, conn)

	// One message past the library's 32KB default read limit, which used to
	// kill the socket. Lines rather than one long run, so the PTY's canonical
	// line buffer never fills up between cat's reads.
	line := strings.Repeat("a", 99) + "\n"
	paste := []byte(strings.Repeat(line, 40*1024/len(line)) + "END\n")

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	if err := conn.Write(ctx, websocket.MessageBinary, paste); err != nil {
		t.Fatalf("write paste: %v", err)
	}

	readUntil(t, conn, "END")
}

func TestResizeFrameReachesTheProcess(t *testing.T) {
	_, conn := attached(t, "sh", "-c", "read _; stty size")

	writeJSON(t, conn, protocol.ResizeFrame{Type: protocol.FrameResize, Cols: 133, Rows: 47})

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	if err := conn.Write(ctx, websocket.MessageBinary, []byte("\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}

	readUntil(t, conn, "47 133")
}

func TestResizeFrameReachesEveryViewer(t *testing.T) {
	sess, first := attached(t, "cat")
	awaitSnapshot(t, first)

	second := attachTo(t, sess, 30, 10)
	readSnapshot(t, second)

	resize := readResize(t, first)
	if resize.Cols != 30 || resize.Rows != 10 {
		t.Fatalf("resize broadcast = %dx%d, want 30x10", resize.Cols, resize.Rows)
	}
	if !strings.HasPrefix(resize.Data, "\x1b[?25l") {
		t.Errorf("resize data = %q, want an authoritative repaint", resize.Data)
	}
}

func TestExitFrameReportsTheStatus(t *testing.T) {
	_, conn := attached(t, "sh", "-c", "exit 3")

	if got := readExitFrame(t, conn); got.Code != 3 {
		t.Errorf("exit code = %d, want 3", got.Code)
	}
}

func TestMalformedControlFramesAreIgnored(t *testing.T) {
	_, conn := attached(t, "cat")

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	// None of these should tear the connection down: a client one version
	// ahead must degrade, not disconnect.
	for _, junk := range []string{
		`not json at all`,
		`{"type":"unknown-frame"}`,
		`{"type":"resize"}`,
		`{"type":"resize","cols":-1,"rows":10}`,
		`{"type":"resize","cols":999999,"rows":10}`,
	} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(junk)); err != nil {
			t.Fatalf("write %q: %v", junk, err)
		}
	}

	// The session must still work afterwards.
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("alive\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	readUntil(t, conn, "alive\r\nalive\r\n")
}

func TestEveryClientSeesTheSameOutput(t *testing.T) {
	sess, first := attached(t, "sh", "-c", "read line; echo \"got:$line\"")

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	second := attachTo(t, sess, 80, 24)
	awaitSnapshot(t, second)

	if err := first.Write(ctx, websocket.MessageBinary, []byte("ping\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}

	readUntil(t, first, "got:ping")
	readUntil(t, second, "got:ping")
}

func TestClientInputFromAnyConnectionReachesTheProcess(t *testing.T) {
	// Prototype 0 has no writer/observer distinction yet: every attached client
	// can type. This test pins the current behaviour so that introducing write
	// control is a deliberate, visible change.
	sess, first := attached(t, "sh", "-c", "read line; echo \"got:$line\"")
	// The first client sends no input, so only its snapshot proves its handler
	// subscribed before the process answers and exits. A client that subscribes
	// later receives that output inside its snapshot, which readUntil skips.
	awaitSnapshot(t, first)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	second := attachTo(t, sess, 80, 24)
	awaitSnapshot(t, second)

	if err := second.Write(ctx, websocket.MessageBinary, []byte("pong\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}

	readUntil(t, first, "got:pong")
}

func TestDisconnectingOneClientLeavesTheSessionRunning(t *testing.T) {
	sess, first := attached(t, "cat")

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	second := attachTo(t, sess, 80, 24)
	// Attached before it goes, because a client that never got as far as
	// subscribing does not prove that losing one leaves the session alone.
	awaitSnapshot(t, second)
	if err := second.CloseNow(); err != nil {
		t.Fatalf("close second client: %v", err)
	}

	if err := first.Write(ctx, websocket.MessageBinary, []byte("still here\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	readUntil(t, first, "still here\r\nstill here\r\n")

	select {
	case <-sess.Exited():
		t.Error("session exited when a client disconnected")
	default:
	}
}

func TestAttachBeginsWithASnapshot(t *testing.T) {
	_, conn := attached(t, "cat")

	snap := readSnapshot(t, conn)
	if snap.Cols != 80 || snap.Rows != 24 {
		t.Errorf("snapshot size = %dx%d, want 80x24", snap.Cols, snap.Rows)
	}
	if snap.Data == "" {
		t.Error("snapshot carried no data")
	}
}

func TestReattachingShowsWhatIsAlreadyOnScreen(t *testing.T) {
	// This is the acceptance criterion in miniature: close the tab, reopen it,
	// and the terminal is as you left it.
	sess, first := attached(t, "cat")

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	if err := first.Write(ctx, websocket.MessageBinary, []byte("remembered\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	readUntil(t, first, "remembered\r\nremembered")

	if err := first.CloseNow(); err != nil {
		t.Fatalf("close first client: %v", err)
	}

	second := attachTo(t, sess, 80, 24)

	if snap := readSnapshot(t, second); !strings.Contains(snap.Data, "remembered") {
		t.Errorf("snapshot did not carry the existing screen: %q", snap.Data)
	}
}
