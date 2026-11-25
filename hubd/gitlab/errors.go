package gitlab

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// APIError contains safe status and backoff information, never upstream bodies,
// URLs or credentials. Callers pause connections rather than retrying requests.
type APIError struct {
	StatusCode       int
	RetryAfter       time.Duration
	RateLimitReset   time.Time
	RateLimitReached bool
}

func (e *APIError) Error() string {
	if e.StatusCode == http.StatusOK && e.RateLimited() {
		return "GitLab connection rate limit reached"
	}
	return fmt.Sprintf("GitLab returned HTTP %d", e.StatusCode)
}

func (e *APIError) Denied() bool {
	return e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden
}

func (e *APIError) NotFound() bool { return e.StatusCode == http.StatusNotFound }

func (e *APIError) RateLimited() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.RateLimitReached
}

func responseError(status int, header http.Header, now time.Time) *APIError {
	e := &APIError{StatusCode: status, RateLimitReached: strings.TrimSpace(header.Get("RateLimit-Remaining")) == "0"}
	if seconds, err := strconv.ParseInt(header.Get("Retry-After"), 10, 32); err == nil && seconds > 0 {
		e.RetryAfter = time.Duration(seconds) * time.Second
	} else if date, err := http.ParseTime(header.Get("Retry-After")); err == nil && date.After(now) {
		e.RetryAfter = date.Sub(now)
	}
	if seconds, err := strconv.ParseInt(header.Get("RateLimit-Reset"), 10, 64); err == nil && seconds > now.Unix() {
		e.RateLimitReset = time.Unix(seconds, 0)
	}
	return e
}
