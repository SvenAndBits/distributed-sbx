package tunnel_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// goldenPath holds the canonical encoding of every kind of frame. The Go side
// writes it; the hub's test suite reads the same file and checks its own codec
// against it. Neither side generates code from the other, and neither side can
// drift without this file changing. Run `make golden` after an intentional
// change to the wire format.
const goldenPath = "../testdata/tunnel/frames.json"

// goldenFrame is one case, with the payload and the bytes on the wire in
// base64 — the frame is binary, and a JSON file has to be able to hold any
// byte, including the ones that are not text.
type goldenFrame struct {
	Name    string `json:"name"`
	Stream  uint32 `json:"stream"`
	Kind    uint8  `json:"kind"`
	Payload string `json:"payload"`
	Encoded string `json:"encoded"`
}

func goldenFrames() []goldenFrame {
	frames := []struct {
		name string
		f    tunnel.Frame
	}{
		{"open", tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen}},
		{"data", tunnel.Frame{
			Stream: 1, Kind: tunnel.KindData,
			Payload: []byte("GET /topics HTTP/1.1\r\nHost: node\r\n\r\n"),
		}},
		{"data with every byte", tunnel.Frame{
			Stream: 2, Kind: tunnel.KindData, Payload: everyByte(),
		}},
		{"data with nothing in it", tunnel.Frame{Stream: 2, Kind: tunnel.KindData}},
		{"close", tunnel.Frame{Stream: 1, Kind: tunnel.KindClose}},
		{"the highest stream id", tunnel.Frame{Stream: 4294967295, Kind: tunnel.KindClose}},
	}

	out := make([]goldenFrame, 0, len(frames))
	for _, c := range frames {
		out = append(out, goldenFrame{
			Name:    c.name,
			Stream:  c.f.Stream,
			Kind:    uint8(c.f.Kind),
			Payload: base64.StdEncoding.EncodeToString(c.f.Payload),
			Encoded: base64.StdEncoding.EncodeToString(tunnel.Append(nil, c.f)),
		})
	}

	return out
}

func everyByte() []byte {
	b := make([]byte, 256)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

func TestGoldenFramesMatch(t *testing.T) {
	encoded, err := json.MarshalIndent(goldenFrames(), "", "  ")
	if err != nil {
		t.Fatalf("encode goldens: %v", err)
	}
	encoded = append(encoded, '\n')

	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("../testdata/tunnel", 0o755); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, encoded, 0o644); err != nil { //nolint:gosec // golden files are committed and read by everyone
			t.Fatalf("write golden: %v", err)
		}
		return
	}

	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden (run with UPDATE_GOLDEN=1 to create): %v", err)
	}

	if string(encoded) != string(want) {
		t.Errorf("frames.json is stale; run `make golden`\n got:\n%s\nwant:\n%s",
			indent(string(encoded)), indent(string(want)))
	}
}

func indent(s string) string {
	return "\t" + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n\t")
}
