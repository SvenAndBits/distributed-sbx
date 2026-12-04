package relayhttp

import (
	"net/http"
	"strings"
	"unicode"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const refusalMessageLimit = 512

// SetRefusal marks a response written by the relay rather than its application.
func SetRefusal(w http.ResponseWriter, message string) {
	// Refusal messages enter an HTTP header: remove control characters and bound
	// their UTF-8 size before passing them to the HTTP server.
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, message)
	var bounded strings.Builder
	for _, r := range strings.TrimSpace(message) {
		if bounded.Len()+len(string(r)) > refusalMessageLimit {
			break
		}
		bounded.WriteRune(r)
	}
	w.Header().Set(protocol.RelayRefusalHeader, bounded.String())
}
