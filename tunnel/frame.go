// Package tunnel multiplexes TCP streams over a single WebSocket.
//
// A node cannot be dialled: it sits behind NAT, in a container, on someone's
// laptop. So the node dials the hub, once, and every connection either side
// wants to make travels down that socket as a numbered stream.
//
// Both sides open streams, and each terminates the other's against its own
// loopback API — which means nothing above this layer knows a tunnel exists:
// the opener does a plain HTTP request to a local port, and the other end
// serves a plain HTTP request from localhost. What is one-directional is the
// socket, not the traffic on it.
package tunnel

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Kind is what a frame does. It occupies the header's flags byte.
//
// It is a value rather than a bitmask: "open and close at once" is not a thing
// this protocol has a meaning for, and a byte that can only be one of three
// things cannot express it by accident.
type Kind uint8

const (
	// KindOpen starts a stream. Either side may send it, and the other answers
	// by dialling its own loopback address. It carries no payload.
	KindOpen Kind = 1

	// KindData carries stream bytes in either direction.
	KindData Kind = 2

	// KindClose ends a stream in both directions. Either side may send it, and
	// after it the stream id means nothing. It carries no payload.
	KindClose Kind = 3
)

func (k Kind) String() string {
	switch k {
	case KindOpen:
		return "open"
	case KindData:
		return "data"
	case KindClose:
		return "close"
	default:
		return fmt.Sprintf("kind(%d)", uint8(k))
	}
}

// nodeOrigin is the bit in a stream id that says which side opened it: clear
// for the hub, set for the node.
//
// Both sides allocate ids, and they allocate them without asking each other, so
// the space has to be split or the two would eventually choose the same number
// for two different connections and interleave their bytes. Splitting it by a
// bit rather than by a negotiated range means an id is self-describing: any
// frame says who opened its stream, which is what lets each side refuse an Open
// that is not the other's to send and makes a log line legible on its own.
const nodeOrigin uint32 = 1 << 31

// openedByNode reports which side allocated this stream id.
func openedByNode(id uint32) bool { return id&nodeOrigin != 0 }

// HeaderSize is the frame header: [streamId uint32][flags uint8][len uint32],
// big-endian.
const HeaderSize = 9

// MaxPayload bounds one frame's payload. It is a sanity limit, not a tuning
// knob: a length prefix arriving from the network decides how much memory the
// reader allocates, and something has to say no.
const MaxPayload = 1 << 20

// ErrIncomplete reports a buffer that does not yet hold a whole frame. It is
// the normal result of reading from a stream transport, not a failure.
var ErrIncomplete = errors.New("tunnel: incomplete frame")

// Frame is one unit on the wire.
type Frame struct {
	Stream  uint32
	Kind    Kind
	Payload []byte
}

// Append encodes a frame onto dst.
func Append(dst []byte, f Frame) []byte {
	dst = binary.BigEndian.AppendUint32(dst, f.Stream)
	dst = append(dst, byte(f.Kind))
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(f.Payload)))

	return append(dst, f.Payload...)
}

// Parse decodes the first frame in buf, returning how many bytes it consumed.
// It returns ErrIncomplete when buf does not hold a whole frame yet.
//
// The returned payload aliases buf, so a caller that keeps it past the next
// read has to copy it. Decoder does.
func Parse(buf []byte) (Frame, int, error) {
	if len(buf) < HeaderSize {
		return Frame{}, 0, ErrIncomplete
	}

	f := Frame{
		Stream: binary.BigEndian.Uint32(buf[0:4]),
		Kind:   Kind(buf[4]),
	}

	length := binary.BigEndian.Uint32(buf[5:9])
	if length > MaxPayload {
		return Frame{}, 0, fmt.Errorf("tunnel: payload of %d bytes exceeds the %d byte limit",
			length, MaxPayload)
	}

	switch f.Kind {
	case KindOpen, KindClose:
		if length != 0 {
			return Frame{}, 0, fmt.Errorf("tunnel: %s frame carries %d bytes of payload",
				f.Kind, length)
		}
	case KindData:
	default:
		return Frame{}, 0, fmt.Errorf("tunnel: unknown frame kind %d", uint8(f.Kind))
	}

	end := HeaderSize + int(length)
	if len(buf) < end {
		return Frame{}, 0, ErrIncomplete
	}

	if length > 0 {
		f.Payload = buf[HeaderSize:end]
	}

	return f, end, nil
}

// Decoder turns a stream of bytes into frames.
//
// The transport underneath is WebSocket, which does preserve message
// boundaries, and the writers here send one frame per message. Decoding from a
// byte stream anyway is what keeps that an implementation detail rather than
// something the format depends on.
type Decoder struct {
	buf []byte
}

// Push feeds a chunk and returns every frame it completed. The returned frames
// own their payloads and stay valid after later calls.
func (d *Decoder) Push(chunk []byte) ([]Frame, error) {
	d.buf = append(d.buf, chunk...)

	var frames []Frame
	for {
		f, n, err := Parse(d.buf)
		if errors.Is(err, ErrIncomplete) {
			break
		}
		if err != nil {
			return frames, err
		}

		// Copied, because d.buf is reused and compacted below.
		if len(f.Payload) > 0 {
			f.Payload = append([]byte(nil), f.Payload...)
		}

		frames = append(frames, f)
		d.buf = d.buf[n:]
	}

	// Compact, so a long-lived decoder does not keep every byte it has ever
	// seen alive behind a slice header pointing into the middle of it.
	if len(d.buf) == 0 {
		d.buf = d.buf[:0:0]
	} else {
		d.buf = append([]byte(nil), d.buf...)
	}

	return frames, nil
}
