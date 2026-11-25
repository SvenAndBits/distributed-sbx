package main

import (
	"bytes"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Execute the real Cobra helper in a child process. The VM suite covers sudo
// and its uid boundary; this test needs neither root nor a system installation.
func TestBackupCommandProcess(t *testing.T) {
	if os.Getenv("DOCTOR_BACKUP_COMMAND_TEST") != "1" {
		return
	}
	command := newBackupCommand(os.Stdout)
	command.SetArgs(os.Args[3:])
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func TestBackupCommandCopiesSQLiteAndReportsRetriesAndMissingDatabase(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) (string, error) {
		t.Helper()
		command := exec.CommandContext(t.Context(), self,
			append([]string{"-test.run=^TestBackupCommandProcess$", "--"}, args...)...)
		command.Env = append(os.Environ(), "DOCTOR_BACKUP_COMMAND_TEST=1")
		said, err := command.CombinedOutput()
		return string(said), err
	}
	path := filepath.Join(t.TempDir(), "hub.db")
	if said, err := invoke(path, "v7.7.0"); err != nil || !strings.Contains(said, "no database yet") {
		t.Fatalf("missing database: %s, %v", said, err)
	}
	live, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Close() })
	if _, err := live.ExecContext(t.Context(), "CREATE TABLE nodes(id TEXT); INSERT INTO nodes VALUES ('live')"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("live WAL required: %v", err)
	}
	if said, err := invoke(path, "v7.7.0"); err != nil || !strings.Contains(said, "backed up to") {
		t.Fatalf("backup: %s, %v", said, err)
	}
	backup := path + ".before-7.7.0"
	snapshot, err := sql.Open("sqlite", "file:"+backup+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Close() })
	var id string
	if err := snapshot.QueryRowContext(t.Context(), "SELECT id FROM nodes").Scan(&id); err != nil || id != "live" {
		t.Fatalf("backup missed committed WAL data: %q, %v", id, err)
	}
	first, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.ExecContext(t.Context(), "INSERT INTO nodes VALUES ('later')"); err != nil {
		t.Fatal(err)
	}
	if said, err := invoke(path, "v7.7.0"); err != nil || !strings.Contains(said, "earlier attempt is kept") {
		t.Fatalf("retry: %s, %v", said, err)
	}
	again, err := os.ReadFile(backup)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("retry overwrote the snapshot: %v", err)
	}
	if said, err := invoke(path); err == nil {
		t.Fatalf("missing release accepted: %s", said)
	}
}
