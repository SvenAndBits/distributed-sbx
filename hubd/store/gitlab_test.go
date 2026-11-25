package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestGitlabConnections(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	first, err := s.SaveGitlab(ctx, 0, "https://GitLab.Example:443/team/", "first-token", 42, "operator", " Work ")
	if err != nil || first.ID == 0 || first.Name != "Work" || first.Revision != 1 || !first.Present || first.Instance != "https://gitlab.example/team" {
		t.Fatalf("first metadata: %+v, %v", first, err)
	}
	second, err := s.SaveGitlab(ctx, 0, first.Instance, "second-token", 42, "operator", "")
	if err != nil || second.ID <= first.ID || second.Name != "operator" {
		t.Fatalf("second metadata: %+v, %v", second, err)
	}
	other, err := s.SaveGitlab(ctx, 0, "https://other.example", "first-token", 42, "other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveGitlab(ctx, 0, first.Instance, "first-token", 43, "other", ""); !errors.Is(err, ErrGitlabConnectionDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.SaveGitlab(ctx, second.ID, first.Instance, "first-token", 42, "operator", ""); !errors.Is(err, ErrGitlabConnectionDuplicate) {
		t.Fatalf("duplicate replacement: %v", err)
	}
	for _, tc := range []struct {
		instance string
		account  int64
	}{{first.Instance, 43}, {other.Instance, 42}} {
		if _, err := s.SaveGitlab(ctx, first.ID, tc.instance, "replacement-token", tc.account, "renamed", ""); !errors.Is(err, ErrGitlabConnectionAccount) {
			t.Fatalf("identity changed: %v", err)
		}
	}
	replaced, err := s.SaveGitlab(ctx, first.ID, first.Instance, "replacement-token", 42, "renamed", "ignored")
	if err != nil || replaced.ID != first.ID || replaced.Name != first.Name || replaced.Login != "renamed" || replaced.LinkedAt != first.LinkedAt || replaced.Revision != 2 {
		t.Fatalf("replacement metadata: %+v, %v", replaced, err)
	}
	credential, err := s.GitlabCredential(ctx, first.ID)
	if err != nil || credential.Token != "replacement-token" {
		t.Fatalf("replacement credential unavailable: %v", err)
	}
	encoded, err := json.Marshal(credential)
	if err != nil || strings.Contains(string(encoded), "replacement-token") || strings.Contains(string(encoded), `"token"`) {
		t.Fatal("credential JSON exposed the token")
	}
	var sealed string
	if err := s.writer.QueryRowContext(ctx, "SELECT token FROM gitlab WHERE id = ?", first.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if sealed == "" || strings.Contains(sealed, "replacement-token") {
		t.Fatal("token was not encrypted")
	}
	if err := s.RenameGitlab(ctx, second.ID, " Personal "); err != nil {
		t.Fatal(err)
	}
	links, err := s.GitlabLinks(ctx)
	if err != nil || len(links) != 3 || links[0] != replaced || links[1].Name != "Personal" || links[2] != other {
		t.Fatalf("ordered metadata: %+v, %v", links, err)
	}
	if err := s.DeleteGitlab(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{s.DeleteGitlab(ctx, first.ID), s.RenameGitlab(ctx, first.ID, "missing")} {
		if !errors.Is(err, ErrGitlabConnectionMissing) {
			t.Fatalf("missing connection: %v", err)
		}
	}
	if _, err := s.GitlabCredential(ctx, first.ID); !errors.Is(err, ErrGitlabConnectionMissing) {
		t.Fatalf("missing credential: %v", err)
	}
	if _, err := s.SaveGitlab(ctx, first.ID, first.Instance, "new", 42, "renamed", ""); !errors.Is(err, ErrGitlabConnectionMissing) {
		t.Fatalf("missing replacement: %v", err)
	}
	s.cipher = nil
	if links, err := s.GitlabLinks(ctx); err != nil || len(links) != 2 {
		t.Fatalf("metadata requires decryption: %v", err)
	}
	if _, err := s.GitlabCredential(ctx, second.ID); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("unavailable key: %v", err)
	}
}

func TestGitlabConnectionValidation(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	for _, tc := range []struct {
		name, instance, token, login string
		account, id                  int64
	}{
		{" ", "https://gitlab.com", "token", "user", 1, 0},
		{strings.Repeat("界", 129), "https://gitlab.com", "token", "user", 1, 0},
		{"line\nname", "https://gitlab.com", "token", "user", 1, 0},
		{"valid", "http://gitlab.com", "token", "user", 1, 0},
		{"valid", "https://gitlab.com", " ", "user", 1, 0},
		{"valid", "https://gitlab.com", "token\n", "user", 1, 0},
		{"valid", "https://gitlab.com", "token", " ", 1, 0},
		{"valid", "https://gitlab.com", "token", "user", 0, 0},
		{"valid", "https://gitlab.com", "token", "user", 1, -1},
	} {
		if _, err := s.SaveGitlab(t.Context(), tc.id, tc.instance, tc.token, tc.account, tc.login, tc.name); !errors.Is(err, ErrInvalidGitlabConnection) {
			t.Fatalf("invalid input accepted: %v", err)
		}
	}
	if links, err := s.GitlabLinks(t.Context()); err != nil || len(links) != 0 {
		t.Fatalf("invalid input persisted: %v", err)
	}
}
