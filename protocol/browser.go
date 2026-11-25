package protocol

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// MaxBrowserURLLength bounds a browser request before it is persisted or opened.
const MaxBrowserURLLength = 8192

const MaxBrowserRequestIDLength = 64

// BrowserRequest asks the operator to open one URL, identified across retries.
type BrowserRequest struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// BrowserReport is the body of hubd's node-facing POST /browser-requests: one
// browser request from a sandbox guest, attributed to the topic whose Vault
// bearer the node authenticated. The guest never names the topic.
type BrowserReport struct {
	TopicID string         `json:"topicId"`
	Request BrowserRequest `json:"request"`
}

func ValidateBrowserURL(raw string) error {
	// Bound caller input and exclude characters browsers interpret inconsistently.
	if len(raw) == 0 || len(raw) > MaxBrowserURLLength || strings.ContainsFunc(raw, unicode.IsControl) {
		return errors.New("browser URL is empty, too long, or contains control characters")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return errors.New("browser URL must be absolute HTTP or HTTPS without user information")
	}
	// Browser callers reject ports outside the unsigned 16-bit range even when net/url accepts them.
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return errors.New("browser URL has an invalid port")
		}
	}
	return nil
}

func ValidateBrowserRequestID(id string) error {
	// IDs are generated random hex or UUIDs; exclude path delimiters and unbounded caller input.
	if len(id) < 16 || len(id) > MaxBrowserRequestIDLength {
		return errors.New("browser request ID must have 16..64 characters")
	}
	if strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
		return errors.New("browser request ID must be alphanumeric or hyphenated")
	}
	return nil
}
