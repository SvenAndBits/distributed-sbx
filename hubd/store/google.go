package store

import (
	"context"
	"errors"
	"fmt"
)

var ErrGoogleChanged = errors.New("google connection changed; start authorization again")

var ErrGoogleClient = errors.New("google client ID and secret are required and must fit within 4096 bytes")

// GoogleStatus contains only facts the operator may read back.
type GoogleStatus struct {
	ClientID          string       `json:"clientId"`
	Configured        bool         `json:"configured"`
	Connected         bool         `json:"connected"`
	ReconnectRequired bool         `json:"reconnectRequired"`
	SecretsAvailable  bool         `json:"secretsAvailable"`
	Subject           string       `json:"subject"`
	Email             string       `json:"email"`
	Revision          int64        `json:"revision"`
	UpdatedAt         string       `json:"updatedAt"`
	LastCheck         *GoogleCheck `json:"lastCheck,omitempty"`
}

type GoogleCheck struct {
	CheckedAt      string `json:"checkedAt"`
	ServiceAccount string `json:"serviceAccount"`
	Stage          string `json:"stage"`
	Error          string `json:"error"`
}

// GoogleCredentials is internal broker input. Its secrets are excluded from
// JSON even if a caller accidentally passes the record to a response encoder.
type GoogleCredentials struct {
	GoogleStatus
	ClientSecret string `json:"-"`
	RefreshToken string `json:"-"`
}

func (s *Store) GoogleStatus(ctx context.Context) (GoogleStatus, error) {
	var status GoogleStatus
	var check GoogleCheck
	err := s.readers.QueryRowContext(ctx, `SELECT client_id, client_id != '' AND client_secret != '',
refresh_token != '' AND reauthenticate = 0, reauthenticate, subject, email, revision, updated_at,
last_check_at, last_check_account, last_check_stage, last_check_error FROM google_connection WHERE id = 1`).Scan(
		&status.ClientID, &status.Configured, &status.Connected, &status.ReconnectRequired, &status.Subject, &status.Email, &status.Revision, &status.UpdatedAt,
		&check.CheckedAt, &check.ServiceAccount, &check.Stage, &check.Error,
	)
	if err != nil {
		return GoogleStatus{}, fmt.Errorf("read Google connection status: %w", err)
	}
	status.SecretsAvailable = s.cipher != nil
	if check.CheckedAt != "" {
		status.LastCheck = &check
	}
	return status, nil
}

// ConfigureGoogle replaces the client and invalidates authorization under the
// previous one. A missing encryption key fails before any database change.
func (s *Store) ConfigureGoogle(ctx context.Context, clientID, clientSecret string) (GoogleStatus, error) {
	const maxClientField = 4096
	if clientID == "" || clientSecret == "" || len(clientID) > maxClientField || len(clientSecret) > maxClientField {
		// Defends the caller: a partial or unbounded client configuration cannot authorize Google.
		return GoogleStatus{}, ErrGoogleClient
	}
	sealed, err := s.encryptSecret(clientSecret)
	if err != nil {
		return GoogleStatus{}, fmt.Errorf("seal Google client secret: %w", err)
	}
	_, err = s.exec(ctx, "ConfigureGoogle", `UPDATE google_connection SET client_id = ?, client_secret = ?,
subject = '', email = '', refresh_token = '', reauthenticate = 0, last_check_at = '', last_check_account = '', last_check_stage = '', last_check_error = '', revision = revision + 1, updated_at = ? WHERE id = 1`, clientID, sealed, s.stamp())
	if err != nil {
		return GoogleStatus{}, fmt.Errorf("configure Google client: %w", err)
	}
	return s.GoogleStatus(ctx)
}

// GoogleCredentials is read only by hubd's broker; no node delivery path may
// return this record. Nodes receive impersonated access tokens instead.
func (s *Store) GoogleCredentials(ctx context.Context) (GoogleCredentials, error) {
	var record GoogleCredentials
	var secret, refresh string
	err := s.readers.QueryRowContext(ctx, `SELECT client_id, client_secret, subject, email, refresh_token,
reauthenticate, revision, updated_at FROM google_connection WHERE id = 1`).Scan(&record.ClientID, &secret, &record.Subject,
		&record.Email, &refresh, &record.ReconnectRequired, &record.Revision, &record.UpdatedAt)
	if err != nil {
		return GoogleCredentials{}, fmt.Errorf("read Google broker credentials: %w", err)
	}
	record.ClientSecret, _, err = s.decryptSecret(secret)
	if err != nil {
		return GoogleCredentials{}, fmt.Errorf("open Google client secret: %w", err)
	}
	record.RefreshToken, _, err = s.decryptSecret(refresh)
	if err != nil {
		return GoogleCredentials{}, fmt.Errorf("open Google refresh credential: %w", err)
	}
	record.Configured = record.ClientID != "" && record.ClientSecret != ""
	record.Connected = record.RefreshToken != "" && !record.ReconnectRequired
	record.SecretsAvailable = s.cipher != nil
	return record, nil
}

// AuthorizeGoogle commits the verified identity and offline grant only if the
// client has not been replaced/disconnected while Google was being asked.
func (s *Store) AuthorizeGoogle(ctx context.Context, revision int64, subject, email, refreshToken string) (GoogleStatus, error) {
	if subject == "" || email == "" || refreshToken == "" {
		// Defends the caller: never persist a connection without its verified identity and renewable grant.
		return GoogleStatus{}, errors.New("google authorization requires identity and refresh credential")
	}
	sealed, err := s.encryptSecret(refreshToken)
	if err != nil {
		return GoogleStatus{}, fmt.Errorf("seal Google authorization: %w", err)
	}
	result, err := s.exec(ctx, "AuthorizeGoogle", `UPDATE google_connection SET subject = ?, email = ?,
refresh_token = ?, reauthenticate = 0, last_check_at = '', last_check_account = '', last_check_stage = '', last_check_error = '', revision = revision + 1, updated_at = ? WHERE id = 1 AND revision = ? AND client_id != '' AND client_secret != ''`, subject, email, sealed, s.stamp(), revision)
	if err != nil {
		return GoogleStatus{}, fmt.Errorf("record Google authorization: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return GoogleStatus{}, fmt.Errorf("check Google authorization revision: %w", err)
	}
	if rows != 1 {
		// Defends the version: a late callback cannot restore a disconnected/reconfigured connection.
		return GoogleStatus{}, ErrGoogleChanged
	}
	return s.GoogleStatus(ctx)
}

// RefreshGoogle retains the existing identity while committing a rotated refresh
// credential. Refresh is serialized by the owning broker, and does not invalidate
// a concurrent operator login attempt against the same client configuration.
func (s *Store) RefreshGoogle(ctx context.Context, revision int64, refreshToken string) error {
	if refreshToken == "" {
		// Defends the caller: clearing authorization is DisconnectGoogle, not a successful refresh.
		return errors.New("google refresh credential is empty")
	}
	sealed, err := s.encryptSecret(refreshToken)
	if err != nil {
		return fmt.Errorf("seal refreshed Google credential: %w", err)
	}
	result, err := s.exec(ctx, "RefreshGoogle", `UPDATE google_connection SET refresh_token = ?, reauthenticate = 0, updated_at = ?
WHERE id = 1 AND revision = ? AND refresh_token != ''`, sealed, s.stamp(), revision)
	if err != nil {
		return fmt.Errorf("keep refreshed Google credential: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check refreshed Google revision: %w", err)
	}
	if rows != 1 {
		// Defends the version: a late refresh cannot recreate authorization after disconnect.
		return ErrGoogleChanged
	}
	return nil
}

func (s *Store) DisconnectGoogle(ctx context.Context) (GoogleStatus, error) {
	_, err := s.exec(ctx, "DisconnectGoogle", `UPDATE google_connection SET subject = '', email = '', refresh_token = '',
reauthenticate = 0, last_check_at = '', last_check_account = '', last_check_stage = '', last_check_error = '', revision = revision + 1, updated_at = ? WHERE id = 1`, s.stamp())
	if err != nil {
		return GoogleStatus{}, fmt.Errorf("disconnect Google: %w", err)
	}
	return s.GoogleStatus(ctx)
}

// RequireGoogleReauthentication records a provider-confirmed invalid grant while
// retaining the identity needed to reconnect as the same human.
func (s *Store) RequireGoogleReauthentication(ctx context.Context, revision int64) error {
	_, err := s.exec(ctx, "RequireGoogleReauthentication", `UPDATE google_connection SET reauthenticate = 1, updated_at = ?
WHERE id = 1 AND revision = ? AND refresh_token != ''`, s.stamp(), revision)
	if err != nil {
		return fmt.Errorf("record Google reauthentication requirement: %w", err)
	}
	return nil
}

// RecordGoogleCheck keeps only scope and result, never tokens or provider bodies.
func (s *Store) RecordGoogleCheck(ctx context.Context, revision int64, account, stage, failure string) error {
	result, err := s.exec(ctx, "RecordGoogleCheck", `UPDATE google_connection SET last_check_at = ?, last_check_account = ?,
last_check_stage = ?, last_check_error = ? WHERE id = 1 AND revision = ?`, s.stamp(), account, stage, failure, revision)
	if err != nil {
		return fmt.Errorf("record Google credential check: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check Google credential-check revision: %w", err)
	}
	if rows != 1 {
		return ErrGoogleChanged
	}
	return nil
}
