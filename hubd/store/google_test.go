package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestGoogleAuthorizationIsSealedAndVersioned(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	configured, err := s.ConfigureGoogle(ctx, "client-fixture", "client-secret-fixture")
	if err != nil {
		t.Fatal(err)
	}
	connected, err := s.AuthorizeGoogle(ctx, configured.Revision, "human-subject", "operator@example.test", "refresh-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !connected.Configured || !connected.Connected || connected.Email != "operator@example.test" {
		t.Fatal("connection facts missing")
	}
	var clientSecret, refresh string
	if err := s.writer.QueryRowContext(ctx, "SELECT client_secret, refresh_token FROM google_connection WHERE id = 1").Scan(&clientSecret, &refresh); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(clientSecret, "client-secret-fixture") || strings.Contains(refresh, "refresh-fixture") {
		t.Fatal("Google secrets stored unsealed")
	}
	credentials, err := s.GoogleCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if credentials.ClientSecret != "client-secret-fixture" || credentials.RefreshToken != "refresh-fixture" {
		t.Fatal("broker could not decrypt its source credentials")
	}
	body, err := json.Marshal(credentials)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "secret-fixture") || strings.Contains(string(body), "refresh-fixture") {
		t.Fatal("source credentials entered a JSON response")
	}
	if err := s.RefreshGoogle(ctx, connected.Revision, "rotated-fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DisconnectGoogle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshGoogle(ctx, connected.Revision, "late-refresh"); !errors.Is(err, ErrGoogleChanged) {
		t.Fatalf("late refresh = %v", err)
	}
	if _, err := s.AuthorizeGoogle(ctx, configured.Revision, "human", "operator@example.test", "late-code"); !errors.Is(err, ErrGoogleChanged) {
		t.Fatalf("late callback = %v", err)
	}
	status, err := s.GoogleStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Connected || !status.Configured {
		t.Fatal("disconnect lost client configuration or restored authorization")
	}
}

func TestGoogleCheckSurvivesReopenAndClearsWithConnection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account string
		stage   string
		failure string
	}{
		{name: "refresh success", stage: "refresh"},
		{name: "refresh failure", stage: "refresh", failure: "authorization_required"},
		{name: "named refresh failure", account: "reader@test.iam.gserviceaccount.com", stage: "refresh", failure: "authorization_required"},
		{name: "impersonation success", account: "reader@test.iam.gserviceaccount.com", stage: "impersonation"},
		{name: "impersonation failure", account: "denied@test.iam.gserviceaccount.com", stage: "impersonation", failure: "permission_denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, replacement := range []bool{false, true} {
				name := "disconnect"
				if replacement {
					name = "replace client"
				}
				t.Run(name, func(t *testing.T) {
					ctx := t.Context()
					path := freshDatabase(t)
					s := openAt(t, path)
					at := epoch
					s.now = func() time.Time { return at }
					configured, err := s.ConfigureGoogle(ctx, "client-fixture", "client-secret-fixture")
					if err != nil {
						t.Fatal(err)
					}
					connected, err := s.AuthorizeGoogle(ctx, configured.Revision, "human-subject", "operator@example.test", "refresh-fixture")
					if err != nil {
						t.Fatal(err)
					}
					if connected.LastCheck != nil {
						t.Fatal("new connection has check evidence before a check")
					}
					at = at.Add(time.Minute)
					want := GoogleCheck{CheckedAt: Stamp(at), ServiceAccount: tc.account, Stage: tc.stage, Error: tc.failure}
					if err := s.RecordGoogleCheck(ctx, connected.Revision, tc.account, tc.stage, tc.failure); err != nil {
						t.Fatal(err)
					}
					at = at.Add(time.Hour)
					status, err := s.GoogleStatus(ctx)
					if err != nil {
						t.Fatal(err)
					}
					assertStoredGoogleCheck(t, status, want)
					if err := s.Close(); err != nil {
						t.Fatal(err)
					}
					reopened := openAt(t, path)
					status, err = reopened.GoogleStatus(ctx)
					if err != nil {
						t.Fatal(err)
					}
					assertStoredGoogleCheck(t, status, want)
					if replacement {
						status, err = reopened.ConfigureGoogle(ctx, "replacement-client", "replacement-secret")
					} else {
						status, err = reopened.DisconnectGoogle(ctx)
					}
					if err != nil {
						t.Fatal(err)
					}
					if status.LastCheck != nil {
						t.Fatal("connection change returned stale Google check evidence")
					}
					if err := reopened.RecordGoogleCheck(ctx, connected.Revision, tc.account, tc.stage, tc.failure); !errors.Is(err, ErrGoogleChanged) {
						t.Fatalf("late check after connection change = %v", err)
					}
					if err := reopened.Close(); err != nil {
						t.Fatal(err)
					}
					cleared := openAt(t, path)
					status, err = cleared.GoogleStatus(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if status.LastCheck != nil {
						t.Fatal("stale Google check evidence survived reopen")
					}
					var check GoogleCheck
					if err := cleared.writer.QueryRowContext(ctx, `SELECT last_check_at, last_check_account, last_check_stage, last_check_error FROM google_connection WHERE id = 1`).Scan(&check.CheckedAt, &check.ServiceAccount, &check.Stage, &check.Error); err != nil {
						t.Fatal(err)
					}
					if check != (GoogleCheck{}) {
						t.Fatalf("connection change hid rather than cleared check evidence: %+v", check)
					}
				})
			}
		})
	}
}

func assertStoredGoogleCheck(t *testing.T, status GoogleStatus, want GoogleCheck) {
	t.Helper()
	if status.LastCheck == nil || *status.LastCheck != want {
		t.Fatalf("persisted Google check = %+v, want %+v", status.LastCheck, want)
	}
	body, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"client-secret-fixture", "refresh-fixture", "operator-access-fixture", "derived-fixture", "private provider detail"} {
		if strings.Contains(string(body), private) {
			t.Fatalf("Google status contains %q", private)
		}
	}
}

func TestGoogleSecretWriteRequiresEncryptionAndSurvivesReopen(t *testing.T) {
	path := freshDatabase(t)
	locked, err := openTest(t.Context(), path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := locked.ConfigureGoogle(t.Context(), "client", "secret"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("unprotected secret write = %v", err)
	}
	if err := locked.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openTest(t.Context(), path, testCipher(t), DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.ConfigureGoogle(t.Context(), "client", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthorizeGoogle(t.Context(), status.Revision, "subject", "operator@example.test", "refresh"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openAt(t, path)
	credentials, err := reopened.GoogleCredentials(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if credentials.RefreshToken != "refresh" || credentials.Subject != "subject" {
		t.Fatal("Google connection was not durable")
	}
	if _, err := reopened.ConfigureGoogle(t.Context(), "new-client", "new-secret"); err != nil {
		t.Fatal(err)
	}
	credentials, err = reopened.GoogleCredentials(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if credentials.Connected || credentials.RefreshToken != "" || credentials.Email != "" {
		t.Fatal("replacing the client retained its old authorization")
	}
}
