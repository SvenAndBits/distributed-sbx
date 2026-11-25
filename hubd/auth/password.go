// Package auth is the way in: the operator's password, the tokens a logged-in
// session carries, and the tickets that get a WebSocket past a browser API that
// cannot send a header.
//
// The hub daemon serves no UI, so the browser talking to it is on another
// origin by design. That changes the shape of everything here from what a
// same-origin hub needed: a bearer token rather than a cookie, and a configured
// list of origins rather than a comparison against the Host header.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"
)

// The operator's password, as it is stored and as it is checked.
//
// A password is the one secret in this system that is not full entropy, so it
// is the one that has to survive a stolen database file. scrypt is deliberately
// slow and needs no more than a supplementary library.
//
// The stored form carries its own parameters — scrypt$N$r$p$salt$hash — so a
// hash written today still verifies if the cost is raised tomorrow. That is not
// a migration; it is what makes one unnecessary. It is also exactly the form
// the Node.js hub wrote, so a database that came from one still logs in.

// Cost. 2^16 is a little over 64 MiB of memory and a fraction of a second.
const (
	costN     = 1 << 16
	costR     = 8
	costP     = 1
	keyLength = 32
	saltBytes = 16
)

// passwordBytes is how much entropy a generated password carries: 96 bits.
const passwordBytes = 12

// group is how many characters go between the dashes of a generated password.
const group = 4

// GeneratePassword mints the password a first run prints.
//
// Hex rather than anything denser because this is read off a terminal and typed
// into a phone, and an alphabet with no ambiguous characters is worth more than
// the eight characters it costs.
func GeneratePassword() (string, error) {
	raw := make([]byte, passwordBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate password: %w", err)
	}

	encoded := hex.EncodeToString(raw)

	var out strings.Builder
	for i := 0; i < len(encoded); i += group {
		if i > 0 {
			out.WriteByte('-')
		}
		out.WriteString(encoded[i : i+group])
	}

	return out.String(), nil
}

// HashPassword returns the stored form of a password.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}

	key, err := scrypt.Key([]byte(password), salt, costN, costR, costP, keyLength)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}

	return strings.Join([]string{
		"scrypt",
		strconv.Itoa(costN),
		strconv.Itoa(costR),
		strconv.Itoa(costP),
		encode(salt),
		encode(key),
	}, "$"), nil
}

// VerifyPassword reports whether password is the one stored was made from.
//
// A stored value this cannot parse is a no, not an error: there is exactly one
// way for it to be malformed — someone edited the database — and that is not a
// login.
func VerifyPassword(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}

	n, errN := strconv.Atoi(parts[1])
	r, errR := strconv.Atoi(parts[2])
	p, errP := strconv.Atoi(parts[3])
	if errN != nil || errR != nil || errP != nil {
		return false
	}

	salt, errSalt := decode(parts[4])
	want, errWant := decode(parts[5])
	if errSalt != nil || errWant != nil || len(want) == 0 {
		return false
	}

	got, err := scrypt.Key([]byte(password), salt, n, r, p, len(want))
	if err != nil {
		// Parameters the algorithm will not accept, which is the same kind of
		// malformed as the cases above.
		return false
	}

	return subtle.ConstantTimeCompare(got, want) == 1
}

// encode and decode are base64url without padding, which is what Node's
// "base64url" writes and therefore what is already in databases.
func encode(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decode(encoded string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode base64url: %w", err)
	}

	return raw, nil
}
