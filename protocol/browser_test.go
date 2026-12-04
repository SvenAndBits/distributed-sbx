package protocol_test

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestBrowserURLValidation(t *testing.T) {
	for _, raw := range []string{"https://example.com/login?state=abc", "http://localhost:3000/a", "https://[::1]/", "https://example.com/" + strings.Repeat("a", protocol.MaxBrowserURLLength-len("https://example.com/"))} {
		if err := protocol.ValidateBrowserURL(raw); err != nil {
			t.Errorf("valid URL %q: %v", raw, err)
		}
	}
	for _, raw := range []string{"", "/login", "file:///etc/passwd", "javascript:alert(1)", "https:///login", "https://user:pass@example.com", "https://example.com:65536/", "https://example.com:99999/", "https://example.com/\n", "https://example.com/\x00", "https://example.com/" + strings.Repeat("a", protocol.MaxBrowserURLLength)} {
		if err := protocol.ValidateBrowserURL(raw); err == nil {
			t.Errorf("accepted invalid URL %q", raw)
		}
	}
}

func TestBrowserRequestIDValidation(t *testing.T) {
	for _, id := range []string{"0123456789abcdef0123456789abcdef", "ed3051a5-9b25-499c-9b40-5ea5f6a8ef98"} {
		if err := protocol.ValidateBrowserRequestID(id); err != nil {
			t.Errorf("valid ID: %v", err)
		}
	}
	for _, id := range []string{"", "short", "0123456789abcdef/", strings.Repeat("a", 65)} {
		if err := protocol.ValidateBrowserRequestID(id); err == nil {
			t.Errorf("accepted ID %q", id)
		}
	}
}
