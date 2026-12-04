// Package httpapi exposes a node's topics over HTTP. It is the only place in the
// daemon that knows about the wire; everything below it deals in processes and
// bytes.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// maxControlFrameBytes bounds a JSON control frame. Control frames are tiny;
// anything larger is a client bug or an attack.
const maxControlFrameBytes = 4 * 1024

// AttachHandler serves the attach WebSocket for one process: a terminal's
// login shell.
//
// See protocol.FrameType for the frame contract: binary messages are raw
// terminal bytes in both directions, text messages are JSON control frames.
type AttachHandler struct {
	Process *pty.Process
	Logger  *slog.Logger
}

func (h *AttachHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The hub proxies these connections, so the browser's Origin is never
		// the daemon's own host. Authentication is the bearer token, not the
		// origin header.
		InsecureSkipVerify: true,
	})
	if err != nil {
		h.log().Debug("attach: accept failed", "err", err)
		return
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort teardown

	conn.SetReadLimit(protocol.InputFrameMost)

	// Reading and writing run concurrently; whichever ends first cancels the
	// other so neither goroutine outlives the connection.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	cols, rows, err := readInitialSize(ctx, conn)
	if err != nil {
		h.log().Debug("attach: initial size failed", "err", err)
		_ = conn.Close(websocket.StatusPolicyViolation, "initial size required")
		return
	}

	att, err := h.Process.AttachResized(cols, rows)
	if err != nil {
		h.log().Debug("attach: resize failed", "err", err)
		_ = conn.Close(websocket.StatusInternalError, "resize failed")
		return
	}
	defer att.Detach()

	// The snapshot must go out before anything else, and before input is
	// accepted: it is the base state that every subsequent chunk builds on.
	if err := writeSnapshot(ctx, conn, att.Snapshot()); err != nil {
		h.log().Debug("attach: snapshot failed", "err", err)
		_ = conn.Close(websocket.StatusInternalError, "snapshot failed")
		return
	}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		h.readLoop(ctx, conn, att)
	}()

	writeErr := h.writeLoop(ctx, conn, att)

	cancel()
	<-readDone

	status, reason := websocket.StatusNormalClosure, ""
	if writeErr != nil && !errors.Is(writeErr, context.Canceled) {
		status, reason = websocket.StatusInternalError, "stream failed"
		// Debug is enough here: the one ending an operator has to hear about —
		// the client falling too far behind — is said at warn by pty itself,
		// which sees it the moment it happens even while this handler is still
		// stuck writing to the socket it is about to give up on.
		h.log().Debug("attach: write loop ended", "err", writeErr)
	}
	_ = conn.Close(status, reason)
}

// readInitialSize obtains the viewer's grid before the atomic snapshot,
// subscription and resize handshake begins.
func readInitialSize(ctx context.Context, conn *websocket.Conn) (uint16, uint16, error) {
	kind, data, err := conn.Read(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("read initial size: %w", err)
	}
	if kind != websocket.MessageText {
		return 0, 0, fmt.Errorf("initial frame is binary")
	}
	if len(data) > maxControlFrameBytes {
		return 0, 0, fmt.Errorf("initial frame is %d bytes", len(data))
	}

	frame, err := decodeResize(data)
	if err != nil {
		return 0, 0, err
	}
	return uint16(frame.Cols), uint16(frame.Rows), nil
}

// writeSnapshot sends the screen a client should start from.
func writeSnapshot(ctx context.Context, conn *websocket.Conn, snap pty.Snapshot) error {
	frame := protocol.SnapshotFrame{
		Type: protocol.FrameSnapshot,
		Data: snap.Data,
		Cols: int(snap.Cols),
		Rows: int(snap.Rows),
	}

	encoded, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode snapshot frame: %w", err)
	}

	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		return fmt.Errorf("write snapshot frame: %w", err)
	}

	return nil
}

// writeResize marks the exact boundary where later output uses these
// dimensions. The client parses everything before it at the preceding size.
func writeResize(ctx context.Context, conn *websocket.Conn, event pty.Event) error {
	encoded, err := json.Marshal(protocol.ResizeFrame{
		Type: protocol.FrameResize,
		Cols: int(event.Cols),
		Rows: int(event.Rows),
		Data: event.Repaint,
	})
	if err != nil {
		return fmt.Errorf("encode resize frame: %w", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		return fmt.Errorf("write resize frame: %w", err)
	}
	return nil
}

// writeLoop forwards process output to the client until the process ends or
// the client goes away.
func (h *AttachHandler) writeLoop(
	ctx context.Context,
	conn *websocket.Conn,
	att *pty.Attachment,
) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err() //nolint:wrapcheck // context errors are inspected by the caller

		case event, ok := <-att.Output():
			if !ok {
				return h.writeExit(ctx, conn, att)
			}
			if event.Data != nil {
				if err := conn.Write(ctx, websocket.MessageBinary, event.Data); err != nil {
					return fmt.Errorf("write output: %w", err)
				}
			} else if err := writeResize(ctx, conn, event); err != nil {
				return err
			}
		}
	}
}

// writeExit reports why the stream ended. A client dropped for lagging is told
// so; reattaching recovers it from a fresh snapshot.
func (h *AttachHandler) writeExit(
	ctx context.Context,
	conn *websocket.Conn,
	att *pty.Attachment,
) error {
	if err := att.Err(); err != nil {
		return fmt.Errorf("attachment ended: %w", err)
	}

	select {
	case <-h.Process.Exited():
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // context errors are inspected by the caller
	}

	frame := protocol.ExitFrame{Type: protocol.FrameExit, Code: h.Process.ExitCode()}

	encoded, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode exit frame: %w", err)
	}

	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		return fmt.Errorf("write exit frame: %w", err)
	}

	return nil
}

// readLoop forwards client input to the process and applies control frames.
func (h *AttachHandler) readLoop(
	ctx context.Context,
	conn *websocket.Conn,
	att *pty.Attachment,
) {
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return
		}

		switch kind {
		case websocket.MessageBinary:
			if _, err := h.Process.Write(data); err != nil {
				h.log().Debug("attach: input rejected", "err", err)
				return
			}

		case websocket.MessageText:
			if len(data) > maxControlFrameBytes {
				h.log().Debug("attach: oversized control frame", "bytes", len(data))
				return
			}
			h.handleControl(att, data)
		}
	}
}

// handleControl applies a JSON control frame. A malformed or unknown frame is
// logged and ignored rather than killing the connection: a client that is a
// version ahead should degrade, not disconnect.
func (h *AttachHandler) handleControl(att *pty.Attachment, data []byte) {
	var probe struct {
		Type protocol.FrameType `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		h.log().Debug("attach: undecodable control frame", "err", err)
		return
	}

	switch probe.Type {
	case protocol.FrameResize:
		frame, err := decodeResize(data)
		if err != nil {
			h.log().Debug("attach: undecodable resize frame", "err", err)
			return
		}
		if err := att.Propose(uint16(frame.Cols), uint16(frame.Rows)); err != nil {
			h.log().Debug("attach: resize failed", "err", err)
		}

	default:
		h.log().Debug("attach: unknown control frame", "type", probe.Type)
	}
}

func decodeResize(data []byte) (protocol.ResizeFrame, error) {
	var frame protocol.ResizeFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return frame, fmt.Errorf("decode resize: %w", err)
	}
	if frame.Type != protocol.FrameResize {
		return frame, fmt.Errorf("frame type is %q", frame.Type)
	}
	if frame.Cols <= 0 || frame.Rows <= 0 ||
		frame.Cols > math.MaxUint16 || frame.Rows > math.MaxUint16 {
		return frame, fmt.Errorf("nonsensical resize %dx%d", frame.Cols, frame.Rows)
	}
	return frame, nil
}

func (h *AttachHandler) log() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}
