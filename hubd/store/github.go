package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var (
	ErrGithubConnectionMissing   = errors.New("GitHub connection not found")
	ErrGithubConnectionAccount   = errors.New("GitHub connection kind and account must match")
	ErrGithubConnectionDuplicate = errors.New("GitHub token already saved")
	ErrInvalidGithubConnection   = errors.New("invalid GitHub connection")
)

const (
	githubColumns = "id, name, login, kind, linked_at, revision, token != ''"
	maxGithubName = 128
)

// GithubLinks lists connection metadata without opening encrypted tokens.
func (s *Store) GithubLinks(ctx context.Context) ([]GithubLink, error) {
	rows, err := s.readers.QueryContext(ctx, "SELECT "+githubColumns+" FROM github ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list GitHub connections: %w", err)
	}
	defer func() { _ = rows.Close() }()
	links := []GithubLink{}
	for rows.Next() {
		var link GithubLink
		if err := rows.Scan(&link.ID, &link.Name, &link.Login, &link.Kind, &link.LinkedAt, &link.Revision, &link.Present); err != nil {
			return nil, fmt.Errorf("read GitHub connection: %w", err)
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list GitHub connections: %w", err)
	}
	return links, nil
}

// GithubCredentials lists usable credentials in stable connection order.
func (s *Store) GithubCredentials(ctx context.Context) ([]GithubCredential, error) {
	rows, err := s.readers.QueryContext(ctx, "SELECT "+githubColumns+", token FROM github WHERE token != '' ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list GitHub credentials: %w", err)
	}
	defer func() { _ = rows.Close() }()
	credentials := []GithubCredential{}
	for rows.Next() {
		var credential GithubCredential
		var sealed string
		if err := rows.Scan(&credential.ID, &credential.Name, &credential.Login, &credential.Kind, &credential.LinkedAt, &credential.Revision, &credential.Present, &sealed); err != nil {
			return nil, fmt.Errorf("read GitHub credential: %w", err)
		}
		credential.Token, _, err = s.decryptSecret(sealed)
		if err != nil {
			return nil, fmt.Errorf("open GitHub connection %d: %w", credential.ID, err)
		}
		credentials = append(credentials, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list GitHub credentials: %w", err)
	}
	return credentials, nil
}

func githubName(name string) (string, error) {
	name = strings.TrimSpace(name)
	// Caller validation: names must remain usable labels with a bounded length.
	if n := utf8.RuneCountInString(name); n < 1 || n > maxGithubName {
		return "", fmt.Errorf("%w: name must contain 1 to %d characters", ErrInvalidGithubConnection, maxGithubName)
	}
	return name, nil
}

// SaveGithub adds a connection or replaces a token after the caller verifies its account.
// Repeated OAuth authorization keeps the existing connection ID and name.
func (s *Store) SaveGithub(ctx context.Context, id int64, kind, token, login, name string) (GithubLink, error) {
	// Caller validation: only verified, nonempty credentials may be saved.
	if id < 0 || (kind != GithubPAT && kind != GithubOAuth) || strings.TrimSpace(token) == "" || strings.TrimSpace(login) == "" {
		return GithubLink{}, ErrInvalidGithubConnection
	}
	if name != "" {
		var err error
		name, err = githubName(name)
		if err != nil {
			return GithubLink{}, err
		}
	}
	sealed, err := s.encryptSecret(token)
	if err != nil {
		return GithubLink{}, fmt.Errorf("seal GitHub token: %w", err)
	}
	return writeValue(ctx, s, "SaveGithub", func(tx *sql.Tx) (GithubLink, error) {
		// Go state: the body assigns id and name, so each run starts from the caller's values.
		id, name := id, name
		if id == 0 && kind == GithubOAuth {
			err := tx.QueryRowContext(ctx, "SELECT id FROM github WHERE kind = 'oauth' AND login = ?", login).Scan(&id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return GithubLink{}, fmt.Errorf("find GitHub OAuth connection: %w", err)
			}
		}
		if id != 0 {
			var savedKind, savedLogin string
			err := tx.QueryRowContext(ctx, "SELECT kind, login FROM github WHERE id = ?", id).Scan(&savedKind, &savedLogin)
			// Caller validation: replacement must target an existing connection for this account.
			if errors.Is(err, sql.ErrNoRows) {
				return GithubLink{}, ErrGithubConnectionMissing
			}
			if err != nil {
				return GithubLink{}, fmt.Errorf("read GitHub account: %w", err)
			}
			if savedKind != kind || savedLogin != login {
				return GithubLink{}, ErrGithubConnectionAccount
			}
		}
		if kind == GithubPAT {
			rows, err := tx.QueryContext(ctx, "SELECT token FROM github WHERE id != ? AND token != ''", id)
			if err != nil {
				return GithubLink{}, fmt.Errorf("check duplicate GitHub token: %w", err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var stored string
				if err := rows.Scan(&stored); err != nil {
					return GithubLink{}, fmt.Errorf("read GitHub token: %w", err)
				}
				other, _, err := s.decryptSecret(stored)
				if err != nil {
					return GithubLink{}, fmt.Errorf("compare GitHub token: %w", err)
				}
				// Caller validation: a PAT must not create duplicate connections.
				if other == token {
					return GithubLink{}, ErrGithubConnectionDuplicate
				}
			}
			if err := rows.Err(); err != nil {
				return GithubLink{}, fmt.Errorf("list duplicate GitHub tokens: %w", err)
			}
			if err := rows.Close(); err != nil {
				return GithubLink{}, fmt.Errorf("close duplicate GitHub tokens: %w", err)
			}
		}
		if id == 0 {
			if name == "" {
				name = login
			}
			if err := tx.QueryRowContext(ctx, "INSERT INTO github (name, kind, token, login, linked_at) VALUES (?, ?, ?, ?, ?) RETURNING id", name, kind, sealed, login, s.stamp()).Scan(&id); err != nil {
				return GithubLink{}, fmt.Errorf("add GitHub connection: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, "UPDATE github SET token = ?, revision = revision + 1 WHERE id = ?", sealed, id); err != nil {
				return GithubLink{}, fmt.Errorf("replace GitHub token: %w", err)
			}
		}
		var link GithubLink
		if err := tx.QueryRowContext(ctx, "SELECT "+githubColumns+" FROM github WHERE id = ?", id).Scan(&link.ID, &link.Name, &link.Login, &link.Kind, &link.LinkedAt, &link.Revision, &link.Present); err != nil {
			return GithubLink{}, fmt.Errorf("read saved GitHub connection: %w", err)
		}
		return link, nil
	})
}

// RenameGithub changes only a connection's label.
func (s *Store) RenameGithub(ctx context.Context, id int64, name string) error {
	name, err := githubName(name)
	if err != nil {
		return err
	}
	return s.changeGithub(ctx, "RenameGithub", "UPDATE github SET name = ? WHERE id = ?", name, id)
}

// DeleteGithub forgets one connection and its token.
func (s *Store) DeleteGithub(ctx context.Context, id int64) error {
	return s.changeGithub(ctx, "DeleteGithub", "DELETE FROM github WHERE id = ?", id)
}

func (s *Store) changeGithub(ctx context.Context, operation, query string, args ...interface{}) error {
	return s.write(ctx, operation, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("change GitHub connection: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count changed GitHub connections: %w", err)
		}
		// Caller validation: missing connection IDs must not report success.
		if n == 0 {
			return ErrGithubConnectionMissing
		}
		return nil
	})
}
