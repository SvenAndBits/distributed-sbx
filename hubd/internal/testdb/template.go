// Package testdb gives database-backed tests independent copies of a schema
// initialized once per test process. Migration tests still open fresh files.
package testdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// FileName is the name of each database copy inside its directory.
const FileName = "hub.sqlite"

// Template returns a fixture factory. initialize must finish all writes and
// close the database, including its WAL, before returning. Only the closed
// file's bytes are shared; each test opens and mutates its own copy.
func Template(initialize func(context.Context, string) error) func(*testing.T) string {
	copyInto := Copier(initialize)
	return func(t *testing.T) string {
		t.Helper()
		path, err := copyInto(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
}

// Copier is Template for callers without a *testing.T, such as a command that
// prepares a database for a test launcher: each call writes a copy named
// FileName into dir and returns its path.
func Copier(initialize func(context.Context, string) error) func(dir string) (string, error) {
	snapshot := sync.OnceValues(func() (data []byte, err error) {
		dir, err := os.MkdirTemp("", "hub-test-schema-")
		if err != nil {
			return nil, fmt.Errorf("create schema directory: %w", err)
		}
		defer func() {
			if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove schema directory: %w", cleanupErr))
			}
		}()
		path := filepath.Join(dir, FileName)
		// The template belongs to the process, not the first parallel caller:
		// that test's cancellation must not poison every later fixture.
		if err := initialize(context.Background(), path); err != nil {
			return nil, fmt.Errorf("initialize schema: %w", err)
		}
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read closed database: %w", err)
		}
		return data, nil
	})
	return func(dir string) (string, error) {
		data, err := snapshot()
		if err != nil {
			return "", fmt.Errorf("initialize database template: %w", err)
		}
		path := filepath.Join(dir, FileName)
		// Caller validation: a launcher's directory may already hold a hub's
		// database, and a copy must not overwrite it.
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return "", fmt.Errorf("create database copy: %w", err)
		}
		_, writeErr := file.Write(data)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return "", fmt.Errorf("copy database template: %w", err)
		}
		return path, nil
	}
}
