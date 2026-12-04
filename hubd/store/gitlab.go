package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
)

var (
	ErrGitlabConnectionMissing   = errors.New("GitLab connection not found")
	ErrGitlabConnectionAccount   = errors.New("GitLab connection instance and account must match")
	ErrGitlabConnectionDuplicate = errors.New("GitLab token already saved for this instance")
	ErrInvalidGitlabConnection   = errors.New("invalid GitLab connection")
)

// GitlabLink is connection metadata; it never includes the account token.
type GitlabLink struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Instance  string `json:"instance"`
	AccountID int64  `json:"accountId"`
	Login     string `json:"login"`
	LinkedAt  string `json:"linkedAt"`
	Revision  int64  `json:"revision"`
	Present   bool   `json:"present"`
}

// GitlabCredential is opened only for hubd requests to its saved instance.
type GitlabCredential struct {
	GitlabLink
	Token string `json:"-"`
}

const (
	gitlabColumns = "id, name, instance, account_id, login, linked_at, revision, token != ''"
	maxGitlabName = 128
)

func gitlabName(name string) (string, error) {
	name = strings.TrimSpace(name)
	// Caller validation: connection labels are bounded single-line operator input.
	if n := utf8.RuneCountInString(name); !utf8.ValidString(name) || n < 1 || n > maxGitlabName || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("%w: name must contain 1 to %d characters on one line", ErrInvalidGitlabConnection, maxGitlabName)
	}
	return name, nil
}

// GitlabLinks reads metadata without requiring the encryption key.
func (s *Store) GitlabLinks(ctx context.Context) ([]GitlabLink, error) {
	rows, err := s.readers.QueryContext(ctx, "SELECT "+gitlabColumns+" FROM gitlab ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list GitLab connections: %w", err)
	}
	defer func() { _ = rows.Close() }()
	links := []GitlabLink{}
	for rows.Next() {
		var link GitlabLink
		if err := rows.Scan(&link.ID, &link.Name, &link.Instance, &link.AccountID, &link.Login, &link.LinkedAt, &link.Revision, &link.Present); err != nil {
			return nil, fmt.Errorf("read GitLab connection: %w", err)
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list GitLab connections: %w", err)
	}
	return links, nil
}

// GitlabCredential opens exactly one credential, without decrypting other accounts.
func (s *Store) GitlabCredential(ctx context.Context, id int64) (GitlabCredential, error) {
	var credential GitlabCredential
	var sealed string
	err := s.readers.QueryRowContext(ctx, "SELECT "+gitlabColumns+", token FROM gitlab WHERE id = ?", id).Scan(
		&credential.ID, &credential.Name, &credential.Instance, &credential.AccountID, &credential.Login,
		&credential.LinkedAt, &credential.Revision, &credential.Present, &sealed,
	)
	// Caller validation: an unknown connection cannot authorize an upstream request.
	if errors.Is(err, sql.ErrNoRows) {
		return credential, ErrGitlabConnectionMissing
	}
	if err != nil {
		return credential, fmt.Errorf("read GitLab credential: %w", err)
	}
	credential.Token, _, err = s.decryptSecret(sealed)
	if err != nil {
		return GitlabCredential{}, fmt.Errorf("open GitLab credential: %w", err)
	}
	return credential, nil
}

// SaveGitlab stores a token after the API has verified its numeric account identity.
// Replacement preserves ID, label and link time while accepting a changed username.
func (s *Store) SaveGitlab(ctx context.Context, id int64, instance, token string, accountID int64, login, name string) (GitlabLink, error) {
	canonical, err := gitlab.CanonicalInstance(instance)
	// Caller validation: only verified accounts and nonempty header-safe tokens may be stored.
	if err != nil || id < 0 || accountID <= 0 || strings.TrimSpace(login) == "" || strings.ContainsFunc(login, unicode.IsControl) || strings.TrimSpace(token) == "" || strings.ContainsFunc(token, unicode.IsControl) {
		return GitlabLink{}, ErrInvalidGitlabConnection
	}
	if name == "" {
		name = login
	}
	name, err = gitlabName(name)
	if err != nil {
		return GitlabLink{}, err
	}
	sealed, err := s.encryptSecret(token)
	if err != nil {
		return GitlabLink{}, fmt.Errorf("seal GitLab token: %w", err)
	}
	return writeValue(ctx, s, "SaveGitlab", func(tx *sql.Tx) (GitlabLink, error) {
		// Go state: the body assigns the new connection's id, so each run starts from the caller's value.
		id := id
		if id != 0 {
			var savedInstance string
			var savedAccount int64
			err := tx.QueryRowContext(ctx, "SELECT instance, account_id FROM gitlab WHERE id = ?", id).Scan(&savedInstance, &savedAccount)
			// Caller validation: replacement cannot change the saved instance or numeric account.
			if errors.Is(err, sql.ErrNoRows) {
				return GitlabLink{}, ErrGitlabConnectionMissing
			}
			if err != nil {
				return GitlabLink{}, fmt.Errorf("read GitLab account: %w", err)
			}
			if savedInstance != canonical || savedAccount != accountID {
				return GitlabLink{}, ErrGitlabConnectionAccount
			}
		}
		rows, err := tx.QueryContext(ctx, "SELECT token FROM gitlab WHERE instance = ? AND id != ? AND token != ''", canonical, id)
		if err != nil {
			return GitlabLink{}, fmt.Errorf("check duplicate GitLab token: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var stored string
			if err := rows.Scan(&stored); err != nil {
				return GitlabLink{}, fmt.Errorf("read GitLab token: %w", err)
			}
			other, _, err := s.decryptSecret(stored)
			if err != nil {
				return GitlabLink{}, fmt.Errorf("compare GitLab token: %w", err)
			}
			// Caller validation: one token must not create duplicate connections on an instance.
			if other == token {
				return GitlabLink{}, ErrGitlabConnectionDuplicate
			}
		}
		if err := rows.Err(); err != nil {
			return GitlabLink{}, fmt.Errorf("check duplicate GitLab token: %w", err)
		}
		if err := rows.Close(); err != nil {
			return GitlabLink{}, fmt.Errorf("close GitLab token query: %w", err)
		}
		if id == 0 {
			if err := tx.QueryRowContext(ctx, "INSERT INTO gitlab (name, instance, account_id, login, token, linked_at) VALUES (?, ?, ?, ?, ?, ?) RETURNING id", name, canonical, accountID, login, sealed, s.stamp()).Scan(&id); err != nil {
				return GitlabLink{}, fmt.Errorf("add GitLab connection: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, "UPDATE gitlab SET token = ?, login = ?, revision = revision + 1 WHERE id = ?", sealed, login, id); err != nil {
				return GitlabLink{}, fmt.Errorf("replace GitLab token: %w", err)
			}
		}
		var link GitlabLink
		if err := tx.QueryRowContext(ctx, "SELECT "+gitlabColumns+" FROM gitlab WHERE id = ?", id).Scan(&link.ID, &link.Name, &link.Instance, &link.AccountID, &link.Login, &link.LinkedAt, &link.Revision, &link.Present); err != nil {
			return GitlabLink{}, fmt.Errorf("read saved GitLab connection: %w", err)
		}
		return link, nil
	})
}

// RenameGitlab changes only the operator's label.
func (s *Store) RenameGitlab(ctx context.Context, id int64, name string) error {
	name, err := gitlabName(name)
	if err != nil {
		return err
	}
	return s.changeGitlab(ctx, "RenameGitlab", "UPDATE gitlab SET name = ? WHERE id = ?", name, id)
}

// DeleteGitlab forgets the saved token, not repositories or the upstream grant.
func (s *Store) DeleteGitlab(ctx context.Context, id int64) error {
	return s.changeGitlab(ctx, "DeleteGitlab", "DELETE FROM gitlab WHERE id = ?", id)
}

func (s *Store) changeGitlab(ctx context.Context, operation string, query string, args ...any) error {
	result, err := s.exec(ctx, operation, query, args...)
	if err != nil {
		return fmt.Errorf("update GitLab connection: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count GitLab connections: %w", err)
	}
	// Caller validation: updating an unknown connection must not report success.
	if n == 0 {
		return ErrGitlabConnectionMissing
	}
	return nil
}
