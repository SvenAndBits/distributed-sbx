package claudecredentials

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ErrDefaultKeychainInTest refuses the default Keychain search list inside a
// test binary. See validateToolTarget.
var ErrDefaultKeychainInTest = errors.New("default Claude Keychain search list refused in a test binary: use a temporary Keychain path or inject a fixture")

// validateToolTarget prevents C-string truncation and security's silent default
// Keychain fallback for a missing explicit store. The file check is not atomic
// with exec; callers must not claim protection from external path replacement.
func validateToolTarget(path string, profile Profile) error {
	if profile.Service == "" || profile.Account == "" || strings.ContainsRune(path+profile.Service+profile.Account, 0) {
		return &Error{Kind: InvalidRequest}
	}
	// Operator credential isolation: an empty path selects the user's default
	// Keychain search list, which holds the operator's real Claude login. Every
	// native metadata read and security invocation passes through here, so a
	// test binary can never read, print or rotate that login, whatever wiring
	// a test reaches. Tests use a temporary Keychain by explicit path. The one
	// exemption is the real-provider refresh proof: a binary built with
	// -tags claude_native_refresh_proof that also has the operator's consent
	// (DISTRIBUTED_CLAUDE_PROVIDER_PROOF) in its environment. The tag alone does
	// not lift the guard.
	if path == "" && testing.Testing() && !operatorConsentedProof() {
		return ErrDefaultKeychainInTest
	}
	if path != "" {
		info, err := os.Lstat(path)
		if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() {
			return &Error{Kind: Unavailable}
		}
	}
	return nil
}

// toolOutput bounds retained stdout while allowing security to finish normally.
// Hex output needs twice the document limit plus its terminating newline.
type toolOutput struct {
	buffer    bytes.Buffer
	oversized bool
}

func (o *toolOutput) Write(p []byte) (int, error) {
	const limit = 2*maxDocumentBytes + 1
	n := len(p)
	if len(p) > limit-o.buffer.Len() {
		o.oversized = true
		p = p[:limit-o.buffer.Len()]
	}
	_, _ = o.buffer.Write(p) // bytes.Buffer.Write cannot fail.
	return n, nil
}

// runSecurity waits for definitive tool exit, including a possible OS dialog.
// Do not use request cancellation, timeouts or retries as a rollback guarantee.
// Credential argv is an accepted exposure for the entire process lifetime.
// Never return cmd, Args, stderr, stdout or an underlying execution error.
func runSecurity(path string, profile Profile, arguments ...string) ([]byte, error) {
	if err := validateToolTarget(path, profile); err != nil {
		return nil, err
	}
	arguments = append(arguments, "-a", profile.Account, "-s", profile.Service)
	if path != "" { // Only explicit initialization may select the default store.
		arguments = append(arguments, path)
	}
	cmd := exec.CommandContext(context.Background(), "/usr/bin/security", arguments...)
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	// Nil stdin/stderr use the null device; secret output stays in memory only.
	var output toolOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, securityExitError(exit.ExitCode())
		}
		return nil, &Error{Kind: Unavailable}
	}
	if output.oversized { // Disk integrity: oversized output is not an absent login.
		return nil, &Error{Kind: Malformed}
	}
	return output.buffer.Bytes(), nil
}

func securityExitError(code int) error {
	// security returns only the low eight bits of OSStatus. Map only documented
	// statuses whose categories are known; unknown failures remain unavailable.
	switch code {
	case 44:
		return nativeError(-25300, false)
	case 36:
		return nativeError(-25308, false)
	case 29:
		return nativeError(-25315, false)
	case 51:
		return nativeError(-25293, false)
	case 128:
		return nativeError(-128, false)
	default:
		return &Error{Kind: Unavailable, ExitCode: code}
	}
}

func securityInitializationError(err error) error {
	// Add-only initialization can report a concurrent creator as a conflict.
	// In contrast, security's -U path can fall back from a failed update to an
	// add: its duplicate exit does not establish a generation conflict.
	var failure *Error
	if errors.As(err, &failure) && failure.ExitCode == 45 {
		return nativeError(-25299, false)
	}
	return err
}

func securityPayload(output []byte) ([]byte, error) {
	data := bytes.TrimSuffix(output, []byte{'\n'})
	// Native JSON starts with an object, so bare hex is unambiguous. Decode
	// non-ASCII output without trimming whitespace belonging to the payload.
	if len(data)%2 == 0 {
		if decoded, err := hex.DecodeString(string(data)); err == nil {
			data = decoded
		}
	}
	if _, err := object(data); err != nil {
		return nil, err
	}
	return data, nil
}
