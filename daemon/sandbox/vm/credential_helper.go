package vm

// EnvCredentialHelper answers git's one credential prompt from the named
// environment variable and stores nothing. The mechanism is value-agnostic:
// what the variable holds is the caller's — a placeholder the sandbox's wire
// substitutes, or on a node's own host the token itself.
//
// The alternative was the credential in a URL, which git writes verbatim into
// a remote's config — at rest on disk, and on the command line of a process
// anything on the machine can read out of /proc. This way the only thing on
// the command line is the helper's text, and the only thing holding the value
// is the environment of the git process itself.
func EnvCredentialHelper(envVar string) string {
	return `!f() { printf 'username=x-access-token\npassword=%s\n' "$` + envVar + `"; }; f`
}
