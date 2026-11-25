package store

import (
	"errors"
	"strings"
	"testing"
)

func TestGithubConnections(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	first, err := s.SaveGithub(ctx, 0, GithubPAT, "one", "operator", " Work ")
	if err != nil || first.ID == 0 || first.Name != "Work" || first.Revision != 1 || !first.Present {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := s.SaveGithub(ctx, 0, GithubPAT, "two", "operator", "")
	if err != nil || second.ID <= first.ID || second.Name != "operator" {
		t.Fatalf("second: %+v %v", second, err)
	}
	if _, err := s.SaveGithub(ctx, 0, GithubPAT, "one", "other", "duplicate"); !errors.Is(err, ErrGithubConnectionDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.SaveGithub(ctx, second.ID, GithubPAT, "one", "operator", ""); !errors.Is(err, ErrGithubConnectionDuplicate) {
		t.Fatalf("duplicate replacement: %v", err)
	}
	for _, kind := range []string{GithubPAT, GithubOAuth} {
		if _, err := s.SaveGithub(ctx, first.ID, kind, "new", "other", ""); !errors.Is(err, ErrGithubConnectionAccount) {
			t.Fatalf("account mismatch: %v", err)
		}
	}
	replaced, err := s.SaveGithub(ctx, first.ID, GithubPAT, "new", "operator", "ignored")
	if err != nil || replaced.ID != first.ID || replaced.Revision != 2 || replaced.Name != first.Name || replaced.LinkedAt != first.LinkedAt {
		t.Fatalf("replace: %+v %v", replaced, err)
	}
	if err := s.RenameGithub(ctx, first.ID, " Renamed "); err != nil {
		t.Fatal(err)
	}
	oauth, err := s.SaveGithub(ctx, 0, GithubOAuth, "oauth-one", "operator", "OAuth")
	if err != nil {
		t.Fatal(err)
	}
	reauthorized, err := s.SaveGithub(ctx, 0, GithubOAuth, "oauth-two", "operator", "ignored")
	if err != nil || reauthorized.ID != oauth.ID || reauthorized.Name != oauth.Name || reauthorized.Revision != 2 {
		t.Fatalf("reauthorize: %+v %v", reauthorized, err)
	}
	credentials, err := s.GithubCredentials(ctx)
	if err != nil || len(credentials) != 3 {
		t.Fatalf("credentials: %+v %v", credentials, err)
	}
	if credentials[0].ID != first.ID || credentials[0].Name != "Renamed" || credentials[0].Token != "new" || credentials[1].Token != "two" || credentials[2].Token != "oauth-two" {
		t.Fatalf("ordered credentials: %+v", credentials)
	}
	if err := s.DeleteGithub(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteGithub(ctx, second.ID); !errors.Is(err, ErrGithubConnectionMissing) {
		t.Fatalf("delete missing: %v", err)
	}
	if err := s.RenameGithub(ctx, second.ID, "missing"); !errors.Is(err, ErrGithubConnectionMissing) {
		t.Fatalf("rename missing: %v", err)
	}
	if _, err := s.SaveGithub(ctx, second.ID, GithubPAT, "x", "operator", ""); !errors.Is(err, ErrGithubConnectionMissing) {
		t.Fatalf("replace missing: %v", err)
	}
	for _, name := range []string{" ", strings.Repeat("界", 129)} {
		if _, err := s.SaveGithub(ctx, 0, GithubPAT, "x", "operator", name); !errors.Is(err, ErrInvalidGithubConnection) {
			t.Fatalf("add invalid name: %v", err)
		}
		if err := s.RenameGithub(ctx, first.ID, name); !errors.Is(err, ErrInvalidGithubConnection) {
			t.Fatalf("rename invalid name: %v", err)
		}
	}
	for _, input := range []struct {
		id                 int64
		kind, token, login string
	}{
		{-1, GithubPAT, "token", "operator"},
		{0, "invalid", "token", "operator"},
		{0, GithubPAT, " ", "operator"},
		{0, GithubPAT, "token", " "},
	} {
		if _, err := s.SaveGithub(ctx, input.id, input.kind, input.token, input.login, ""); !errors.Is(err, ErrInvalidGithubConnection) {
			t.Fatalf("invalid connection %+v: %v", input, err)
		}
	}
}
