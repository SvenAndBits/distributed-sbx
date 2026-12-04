package tunnel_test

import (
	"bytes"
	"errors"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

func TestAFrameSurvivesARoundTrip(t *testing.T) {
	cases := []tunnel.Frame{
		{Stream: 1, Kind: tunnel.KindOpen},
		{Stream: 1, Kind: tunnel.KindData, Payload: []byte("GET /topics HTTP/1.1\r\n\r\n")},
		{Stream: 4294967295, Kind: tunnel.KindClose},
		{Stream: 7, Kind: tunnel.KindData, Payload: bytes.Repeat([]byte{0x00, 0xff}, 4096)},
	}

	for _, want := range cases {
		t.Run(want.Kind.String(), func(t *testing.T) {
			encoded := tunnel.Append(nil, want)

			if len(encoded) != tunnel.HeaderSize+len(want.Payload) {
				t.Fatalf("encoded %d bytes, want %d", len(encoded), tunnel.HeaderSize+len(want.Payload))
			}

			got, n, err := tunnel.Parse(encoded)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if n != len(encoded) {
				t.Errorf("consumed %d bytes, want %d", n, len(encoded))
			}
			if got.Stream != want.Stream || got.Kind != want.Kind {
				t.Errorf("header = %d/%s, want %d/%s", got.Stream, got.Kind, want.Stream, want.Kind)
			}
			if !bytes.Equal(got.Payload, want.Payload) {
				t.Errorf("payload = %q, want %q", got.Payload, want.Payload)
			}
		})
	}
}

// A byte at a time is the worst case a stream transport can hand a decoder, and
// the one where an off-by-one in the buffering shows up.
func TestFramesArriveWhateverTheChunking(t *testing.T) {
	frames := []tunnel.Frame{
		{Stream: 1, Kind: tunnel.KindOpen},
		{Stream: 1, Kind: tunnel.KindData, Payload: []byte("hello")},
		{Stream: 2, Kind: tunnel.KindOpen},
		{Stream: 1, Kind: tunnel.KindClose},
	}

	var wire []byte
	for _, f := range frames {
		wire = tunnel.Append(wire, f)
	}

	for _, chunk := range []int{1, 3, tunnel.HeaderSize, len(wire)} {
		t.Run("chunks of "+strconv.Itoa(chunk), func(t *testing.T) {
			var decoder tunnel.Decoder
			var got []tunnel.Frame

			for start := 0; start < len(wire); start += chunk {
				end := min(start+chunk, len(wire))

				decoded, err := decoder.Push(wire[start:end])
				if err != nil {
					t.Fatalf("Push: %v", err)
				}
				got = append(got, decoded...)
			}

			if len(got) != len(frames) {
				t.Fatalf("decoded %d frames, want %d", len(got), len(frames))
			}
			for i, want := range frames {
				if got[i].Stream != want.Stream || got[i].Kind != want.Kind {
					t.Errorf("frame %d = %d/%s, want %d/%s",
						i, got[i].Stream, got[i].Kind, want.Stream, want.Kind)
				}
				if !bytes.Equal(got[i].Payload, want.Payload) {
					t.Errorf("frame %d payload = %q, want %q", i, got[i].Payload, want.Payload)
				}
			}
		})
	}
}

// A decoded payload has to outlive the buffer it arrived in, or a caller that
// holds onto one sees it rewritten by the next chunk.
func TestDecodedPayloadsAreNotAliased(t *testing.T) {
	var decoder tunnel.Decoder

	first, err := decoder.Push(tunnel.Append(nil, tunnel.Frame{
		Stream: 1, Kind: tunnel.KindData, Payload: []byte("first"),
	}))
	if err != nil {
		t.Fatalf("Push: %v", err)
	}

	if _, err := decoder.Push(tunnel.Append(nil, tunnel.Frame{
		Stream: 1, Kind: tunnel.KindData, Payload: []byte("second"),
	})); err != nil {
		t.Fatalf("Push: %v", err)
	}

	if string(first[0].Payload) != "first" {
		t.Errorf("payload became %q after a later push", first[0].Payload)
	}
}

func TestAnIncompleteFrameIsNotAnError(t *testing.T) {
	encoded := tunnel.Append(nil, tunnel.Frame{
		Stream: 1, Kind: tunnel.KindData, Payload: []byte("hello"),
	})

	for _, prefix := range []int{0, 1, tunnel.HeaderSize, len(encoded) - 1} {
		if _, _, err := tunnel.Parse(encoded[:prefix]); !errors.Is(err, tunnel.ErrIncomplete) {
			t.Errorf("Parse of %d bytes = %v, want ErrIncomplete", prefix, err)
		}
	}
}

// Anything the encoder cannot have produced came from a peer that is broken or
// hostile, and either way the tunnel is done.
func TestNonsenseOnTheWireIsRejected(t *testing.T) {
	cases := map[string][]byte{
		"unknown kind":     {0, 0, 0, 1, 9, 0, 0, 0, 0},
		"open with a body": {0, 0, 0, 1, byte(tunnel.KindOpen), 0, 0, 0, 1, 'x'},
		"close with a body": {
			0, 0, 0, 1, byte(tunnel.KindClose), 0, 0, 0, 1, 'x',
		},
		"payload past the limit": {0, 0, 0, 1, byte(tunnel.KindData), 0xff, 0xff, 0xff, 0xff},
	}

	for name, wire := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := tunnel.Parse(wire); err == nil || errors.Is(err, tunnel.ErrIncomplete) {
				t.Errorf("Parse = %v, want a rejection", err)
			}

			var decoder tunnel.Decoder
			if _, err := decoder.Push(wire); err == nil {
				t.Error("Push accepted it")
			}
		})
	}
}
