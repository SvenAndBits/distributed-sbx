package nodes

import "net/http"

// HTTPClient preserves the configured transport and deadlines, but never lets a
// credential-bearing node request follow a redirect. Go otherwise forwards the
// bearer to the same hostname even when the destination port belongs to an app.
func HTTPClient(base *http.Client) *http.Client {
	if base == nil {
		// Production uses the standard transport unless a caller supplies one.
		base = http.DefaultClient
	}
	client := *base
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}
