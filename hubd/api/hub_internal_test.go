package api

import "testing"

// The public address an operator gives is the one thing about this hub that
// nothing can derive, so what it turns into is worth pinning down — including
// the cases where the honest answer is nothing at all.
func TestTheEnrollUrlIsTheOperatorsAddressAsASocket(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		given string
		want  string
	}{
		{"https://hub.example", "wss://hub.example/enroll"},
		{"http://hub.example:3000", "ws://hub.example:3000/enroll"},
		// A hub behind a proxy that gives it a path keeps the path.
		{"https://example.com/hub", "wss://example.com/hub/enroll"},
		{"https://example.com/hub/", "wss://example.com/hub/enroll"},
		// Nothing said, nothing offered.
		{"", ""},
		// Half an address is worse than none, because an operator would paste
		// it: a scheme no node dials yields nothing rather than a socket URL
		// built out of hope.
		{"hub.example", ""},
		{"ftp://hub.example", ""},
		{"://nonsense", ""},
	} {
		if got := enrollURL(c.given); got != c.want {
			t.Errorf("enrollURL(%q) = %q, want %q", c.given, got, c.want)
		}
	}
}
