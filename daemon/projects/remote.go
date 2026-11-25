package projects

import "strings"

// RepoOf reads "owner/name" out of a git remote URL, in the two shapes git
// actually writes: a URL with a scheme, and scp-like `git@host:owner/name`.
// It does not check the host: callers compare the result with the topic's
// project, which names its own instance.
func RepoOf(remote string) (string, bool) {
	if remote == "" {
		return "", false
	}

	start := 0
	if scheme := strings.Index(remote, "://"); scheme >= 0 {
		slash := strings.IndexByte(remote[scheme+3:], '/')
		if slash < 0 {
			return "", false
		}
		start = scheme + 3 + slash + 1
	} else if at := strings.IndexByte(remote, '@'); at >= 0 {
		colon := strings.IndexByte(remote, ':')
		if colon < at {
			return "", false
		}
		start = colon + 1
	} else {
		return "", false
	}

	path := strings.TrimSuffix(strings.TrimSuffix(remote[start:], "/"), ".git")
	owner, name, found := strings.Cut(path, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", false
	}

	return path, true
}
