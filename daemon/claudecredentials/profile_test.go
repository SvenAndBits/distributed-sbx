package claudecredentials

import (
	"errors"
	"testing"
)

func TestClaudeProfileNativeIdentity(t *testing.T) {
	// Service suffixes are outputs of $U/BV/rD evaluated from the published
	// darwin-arm64 2.1.319 bundle, not hashes computed by the code under test.
	// Registry tarball SHA-1: cfb3abde7ef7d28ae3a2c3935663353c43b573a4.
	const home = "/Users/test"
	for _, tc := range []struct {
		name, dir, hash, account string
		env                      []string
	}{
		{name: "default", dir: home + "/.claude", account: "os-user"},
		{name: "environment account", env: []string{"USER=login-user"}, dir: home + "/.claude", account: "login-user"},
		{name: "unsafe account", env: []string{"USER=bad\"name"}, dir: home + "/.claude", account: "claude-code-user"},
		{name: "explicit default", env: []string{"CLAUDE_CONFIG_DIR=" + home + "/.claude"}, dir: home + "/.claude", hash: "462977e4", account: "os-user"},
		{name: "custom", env: []string{"CLAUDE_CONFIG_DIR=/profiles/custom"}, dir: "/profiles/custom", hash: "8a36ebcd", account: "os-user"},
		{name: "spelling retained", env: []string{"CLAUDE_CONFIG_DIR=../custom/"}, dir: "../custom/", hash: "830eac1e", account: "os-user"},
		{name: "empty config", env: []string{"CLAUDE_CONFIG_DIR="}, dir: "", account: "os-user"},
		{name: "NFC", env: []string{"CLAUDE_CONFIG_DIR=/profiles/cafe\u0301"}, dir: "/profiles/café", hash: "4bee4e79", account: "os-user"},
		{name: "secure override", env: []string{"CLAUDE_CONFIG_DIR=/profiles/other", "CLAUDE_SECURESTORAGE_CONFIG_DIR=/profiles/secure"}, dir: "/profiles/secure", hash: "16006495", account: "os-user"},
		{name: "empty secure override", env: []string{"CLAUDE_CONFIG_DIR=/profiles/other", "CLAUDE_SECURESTORAGE_CONFIG_DIR="}, dir: home + "/.claude", account: "os-user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile, err := ResolveProfile(home, tc.env, "os-user")
			if err != nil {
				t.Fatal(err)
			}
			service := "Claude Code-credentials"
			if tc.hash != "" {
				service += "-" + tc.hash
			}
			if profile != (Profile{Directory: tc.dir, Service: service, Account: tc.account}) {
				t.Fatalf("profile = %+v, want directory=%q service=%q account=%q", profile, tc.dir, service, tc.account)
			}
		})
	}
}

func TestClaudeProfileUnsupportedOAuthVariant(t *testing.T) {
	_, err := ResolveProfile("/Users/test", []string{"CLAUDE_CODE_CUSTOM_OAUTH_URL=https://unknown.invalid"}, "test")
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != UnsupportedProfile {
		t.Fatalf("error = %v", err)
	}
}
