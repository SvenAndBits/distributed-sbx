package claudecredentials

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Profile identifies a native Claude credential without reading credential files.
// Directory is the secure-storage directory, not necessarily CLAUDE_CONFIG_DIR.
type Profile struct {
	Directory string
	Service   string
	Account   string
}

// ResolveProfile follows the production OAuth identity functions $U, BV and rD
// in @anthropic-ai/claude-code-darwin-arm64 2.1.319. An explicitly set config
// directory (even ~/.claude) has a different service from the implicit default.
// Hash the NFC-normalized spelling, not a cleaned/absolute/symlink-resolved path.
// The caller supplies the daemon's home, environment and OS username; a doctor's
// invoking environment is not evidence of the daemon's identity.
func ResolveProfile(home string, env []string, username string) (Profile, error) {
	lookup := func(key string) (string, bool) {
		for i := len(env) - 1; i >= 0; i-- {
			if value, ok := strings.CutPrefix(env[i], key+"="); ok {
				return value, true
			}
		}
		return "", false
	}
	// Non-production OAuth service variants are not covered by this resolver.
	if value, _ := lookup("CLAUDE_CODE_CUSTOM_OAUTH_URL"); value != "" {
		return Profile{}, &Error{Kind: UnsupportedProfile}
	}
	config, set := lookup("CLAUDE_CONFIG_DIR")
	dir := filepath.Join(home, ".claude")
	if set {
		dir = config
	}
	dir = norm.NFC.String(dir)
	hashInput := dir
	hashed := config != ""
	if secure, present := lookup("CLAUDE_SECURESTORAGE_CONFIG_DIR"); present {
		hashInput = norm.NFC.String(secure)
		hashed = secure != ""
		dir = hashInput
		if secure == "" {
			dir = norm.NFC.String(filepath.Join(home, ".claude"))
		}
	}
	service := "Claude Code-credentials"
	if hashed {
		sum := sha256.Sum256([]byte(hashInput))
		service += "-" + hex.EncodeToString(sum[:4])
	}
	account, _ := lookup("USER")
	if account == "" {
		account = username
	}
	// Claude substitutes a fixed account for names unsafe in its security command.
	if !regexp.MustCompile(`^[a-zA-Z0-9._-]+$`).MatchString(account) {
		account = "claude-code-user"
	}
	return Profile{Directory: dir, Service: service, Account: account}, nil
}
