package relayhttp

import (
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestSetRefusal(t *testing.T) {
	for _, tt := range []struct {
		name, message, want string
	}{
		{"plain", "Relay lease ended", "Relay lease ended"},
		{"controls", "\r\nRelay\trefused\x00\n", "Relay refused"},
		{"bounded", strings.Repeat("a", 600), strings.Repeat("a", refusalMessageLimit)},
		{"utf8", strings.Repeat("€", 200), strings.Repeat("€", refusalMessageLimit/3)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			w.Header().Set(protocol.RelayRefusalHeader, "previous")
			SetRefusal(w, tt.message)
			got := w.Header().Get(protocol.RelayRefusalHeader)
			if got != tt.want || !utf8.ValidString(got) {
				t.Fatalf("refusal = %q, want %q", got, tt.want)
			}
		})
	}
}
