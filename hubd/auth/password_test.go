package auth_test

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// nodeHash is a hash the Node.js hub wrote, for the password below. It is here
// verbatim because the point of the format is that a database written by that
// hub still logs in against this one, and the only way to test that is with
// something that hub actually produced.
const (
	nodeHash     = "scrypt$65536$8$1$KDIxywbvPEjd3E_I9NQWaA$oLxwg4Q7ovAx6LUPQEU_8BmknSZNKfKgOiHQmLFzxrA"
	nodePassword = "correct horse battery staple"
)

func TestAPasswordTheNodeHubHashedStillVerifies(t *testing.T) {
	t.Parallel()

	if !auth.VerifyPassword(nodePassword, nodeHash) {
		t.Fatal("a hash written by the Node.js hub does not verify here")
	}

	if auth.VerifyPassword("not it", nodeHash) {
		t.Fatal("the wrong password verified")
	}
}

func TestAHashThisHubWritesVerifiesAgainstItself(t *testing.T) {
	t.Parallel()

	stored, err := auth.HashPassword("a password")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	if !strings.HasPrefix(stored, "scrypt$65536$8$1$") {
		t.Fatalf("stored = %q, want the self-describing form with the current cost", stored)
	}
	if !auth.VerifyPassword("a password", stored) {
		t.Fatal("the password it was made from does not verify")
	}
	if auth.VerifyPassword("a password ", stored) {
		t.Fatal("a password that differs by a space verified")
	}
}

func TestTwoHashesOfOnePasswordDiffer(t *testing.T) {
	t.Parallel()

	first, err := auth.HashPassword("same")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	second, err := auth.HashPassword("same")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	// Different salts, so a stolen database says nothing about which operators
	// chose the same password.
	if first == second {
		t.Fatal("two hashes of one password are identical, so the salt is not random")
	}
}

func TestAStoredValueNobodyCanParseIsANo(t *testing.T) {
	t.Parallel()

	for _, stored := range []string{
		"",
		"scrypt",
		"scrypt$65536$8$1$only-five-parts",
		"argon2$65536$8$1$c2FsdA$aGFzaA",
		"scrypt$notanumber$8$1$c2FsdA$aGFzaA",
		"scrypt$65536$8$1$c2FsdA$!!!not base64!!!",
		"scrypt$65536$8$1$c2FsdA$",
	} {
		if auth.VerifyPassword("anything", stored) {
			t.Fatalf("stored %q was accepted", stored)
		}
	}
}

func TestAGeneratedPasswordIsDashedHex(t *testing.T) {
	t.Parallel()

	password, err := auth.GeneratePassword()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	groups := strings.Split(password, "-")
	if len(groups) != 6 {
		t.Fatalf("password = %q, want six groups of four", password)
	}
	for _, group := range groups {
		if len(group) != 4 {
			t.Fatalf("password = %q, want groups of four", password)
		}
		if strings.Trim(group, "0123456789abcdef") != "" {
			t.Fatalf("password = %q, want hex so it can be read off a terminal", password)
		}
	}

	other, err := auth.GeneratePassword()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if other == password {
		t.Fatal("two generated passwords are the same")
	}
}
