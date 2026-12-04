package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func claudeProfile() (claudecredentials.Profile, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return claudecredentials.Profile{}, &claudecredentials.Error{Kind: claudecredentials.Unavailable}
	}
	account, err := user.Current()
	if err != nil {
		return claudecredentials.Profile{}, &claudecredentials.Error{Kind: claudecredentials.Unavailable}
	}
	profile, err := claudecredentials.ResolveProfile(home, os.Environ(), account.Username)
	if err != nil {
		return profile, fmt.Errorf("resolve Claude profile: %w", err)
	}
	return profile, nil
}

// check is an offline read by this executable, never proof of daemon access.
// authorize is the sole foreground initialization path. All tool reads may
// display OS dialogs. This action never
// rewrites an existing item or tests write permission with a credential update.
func newClaudeKeychainCommand(out *output, keychain claudecredentials.Keychain) *cobra.Command {
	root := jsonCommand(&cobra.Command{Use: "claude-keychain", Short: "Check or authorize native Claude Keychain reads"})
	for _, action := range []string{"check", "authorize"} {
		root.AddCommand(jsonCommand(&cobra.Command{
			Use: action, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				profile, err := claudeProfile()
				r := diag.ClaudeAccess{Context: "offline", Profile: profile.Service}
				switch {
				case err != nil:
					r.Outcome = claudeFailure(err)
				case action == "authorize" && !claudeAuthorizationContext(cmd):
					r.Outcome = "desktop-session-required"
				default:
					if action == "check" {
						var observation diag.ClaudeObservation
						r = observation.Observe(cmd.Context(), profile.Service, func() diag.ClaudeAccess {
							return claudeKeychainAction(keychain, profile, false)
						})
						r.Context = "offline"
					} else {
						r = claudeKeychainAction(keychain, profile, true)
					}
				}
				if err := out.write(r); err != nil {
					return err
				}
				initialized := action == "authorize" && r.Outcome == "not-logged-in" && r.ReadAccess
				if r.Outcome != "readable" && !initialized {
					return renderedError{fmt.Errorf("native Claude Keychain: %s (offline read only)", r.Outcome)}
				}
				return nil
			},
		}))
	}
	return root
}

func claudeAuthorizationContext(cmd *cobra.Command) bool {
	input, ok := cmd.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(input.Fd())) && diag.DesktopSession(cmd.Context())
}

func claudeKeychainAction(k claudecredentials.Keychain, profile claudecredentials.Profile, authorize bool) diag.ClaudeAccess {
	if !authorize {
		return claudeRead(k, profile)
	}
	_, err := k.ReadNative(profile)
	var failure *claudecredentials.Error
	if errors.As(err, &failure) && failure.Kind == claudecredentials.Missing {
		err = k.InitializeNative(profile, []byte(`{}`))
		if err == nil {
			_, err = k.ReadNative(profile)
		}
	}
	if err != nil {
		return diag.ClaudeAccess{Context: "offline", Profile: profile.Service, Outcome: claudeFailure(err)}
	}
	// Verify a fresh read from this account/security session. This does not prove
	// access from the daemon's session or guarantee future dialog-free access.
	return claudeRead(k, profile)
}

// Native code belongs to the node, not the pure-Go diagnostic document or
// doctor. Initialized empty storage is readable, but is not a Claude login.
func claudeRead(k claudecredentials.Keychain, profile claudecredentials.Profile) diag.ClaudeAccess {
	r := diag.ClaudeAccess{Context: "offline", Profile: profile.Service}
	item, err := k.ReadNative(profile)
	if err != nil {
		r.Outcome = claudeFailure(err)
		return r
	}
	r.ReadAccess = true
	var document struct {
		OAuth *struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	switch {
	case json.Unmarshal(item.Payload(), &document) != nil:
		r.Outcome = string(claudecredentials.Malformed)
	case document.OAuth == nil || document.OAuth.AccessToken == "":
		r.Outcome = "not-logged-in"
	default:
		r.Outcome = "readable"
	}
	return r
}

func claudeFailure(err error) string {
	var failure *claudecredentials.Error
	if errors.As(err, &failure) {
		return string(failure.Kind)
	}
	return string(claudecredentials.Unavailable)
}
