//go:build !darwin

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// recoverHost is a fake Linux machine for the recover verb: a temporary root for
// the drop-in, a fake TPM, and systemctl recorded rather than run.
func recoverHost(t *testing.T, present bool) setup.Host {
	t.Helper()
	root := t.TempDir()
	euid := 0 // root, so a machine with nothing turned on resolves to the system unit

	return setup.Host{
		Root:   root,
		Home:   root,
		GOOS:   "linux",
		Euid:   &euid,
		Sealer: &fakeSealer{present: present},
		Run: func(_ context.Context, _ string, _ ...string) (string, error) {
			return "", nil
		},
	}
}

// plantRecoverable writes the state a machine holds after setup — a recovery
// keyslot for a known DEK, and an old sealed file — into the data directory of a
// hub test database, and returns the arguments that name that database, the
// data directory and the recovery code.
func plantRecoverable(t *testing.T) (database []string, dir, code string, dek []byte) {
	t.Helper()

	d := storetest.New(t)
	database = hubdArgs(t, d)
	dir = d.DataDir()

	dek, err := crypt.NewDEK()
	if err != nil {
		t.Fatalf("NewDEK: %v", err)
	}
	code, err = crypt.GenerateRecoveryPassphrase()
	if err != nil {
		t.Fatalf("passphrase: %v", err)
	}
	blob, err := crypt.WrapRecovery(dek, code)
	if err != nil {
		t.Fatalf("WrapRecovery: %v", err)
	}
	marshalled, err := blob.Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub-dek.recovery.json"), marshalled, 0o600); err != nil {
		t.Fatalf("write recovery blob: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub-dek.cred"), []byte("old seal"), 0o600); err != nil {
		t.Fatalf("write old seal: %v", err)
	}

	return database, dir, code, dek
}

func TestRecoverReSealsFromTheCodeOnStdin(t *testing.T) {
	database, dir, code, dek := plantRecoverable(t)

	host := recoverHost(t, true)
	var out bytes.Buffer
	cmd := newRecoverCommand(host, &out, &out, strings.NewReader(code+"\n"))
	if err := execute(t.Context(), cmd, database, &out); err != nil {
		t.Fatalf("recover: %v\n%s", err, out.String())
	}

	// The sealed file now holds this machine's seal of the recovered DEK.
	sealed, err := os.ReadFile(filepath.Join(dir, "hub-dek.cred"))
	if err != nil {
		t.Fatalf("read re-sealed key: %v", err)
	}
	if !bytes.Equal(sealed, append([]byte("SEALED:"), dek...)) {
		t.Errorf("sealed file = %q, want this machine's seal of the recovered DEK", sealed)
	}

	// A hub carried to a new machine needs the unit pointed at the re-sealed key,
	// or systemd never unseals it. recover writes the drop-in, so the migration is
	// complete without a second `setup`.
	dropin := filepath.Join(host.Root, "etc", "systemd", "system",
		"distributed-hubd.service.d", "hub-dek.conf")
	content, err := os.ReadFile(dropin)
	if err != nil {
		t.Fatalf("recover left no credential drop-in: %v", err)
	}
	if !strings.Contains(string(content), "LoadCredentialEncrypted=hub-dek:"+
		filepath.Join(dir, "hub-dek.cred")) {
		t.Errorf("drop-in = %q, want it to load the re-sealed key", content)
	}
}

func TestRecoverRejectsAWrongCode(t *testing.T) {
	database, dir, _, _ := plantRecoverable(t)

	host := recoverHost(t, true)
	var out bytes.Buffer
	cmd := newRecoverCommand(host, &out, &out, strings.NewReader("WRONG111-WRONG222-WRONG333\n"))
	err := execute(t.Context(), cmd, database, &out)
	if err == nil {
		t.Fatal("recover accepted a wrong code")
	}
	if !strings.Contains(err.Error(), "does not open") {
		t.Errorf("error = %v, want it to say the code does not open the keyslot", err)
	}

	// The old seal is untouched.
	sealed, _ := os.ReadFile(filepath.Join(dir, "hub-dek.cred"))
	if string(sealed) != "old seal" {
		t.Errorf("the sealed file was rewritten by a failed recovery: %q", sealed)
	}
}

// The recovery code is read from the terminal or a pipe, never from an argument:
// argv is readable by everything on the machine.
func TestRecoverCodeIsNotAnArgument(t *testing.T) {
	database, _, code, _ := plantRecoverable(t)

	host := recoverHost(t, true)
	var out bytes.Buffer
	cmd := newRecoverCommand(host, &out, &out, strings.NewReader("ignored\n"))
	err := execute(t.Context(), cmd, append(database, code), &out)
	if err == nil {
		t.Fatal("recover took the code off the command line")
	}
	if !strings.Contains(err.Error(), "unexpected arguments") {
		t.Errorf("error = %v, want it to refuse the argument", err)
	}
}

func TestRecoverRefusesAnEmptyCode(t *testing.T) {
	database, _, _, _ := plantRecoverable(t)

	host := recoverHost(t, true)
	var out bytes.Buffer
	cmd := newRecoverCommand(host, &out, &out, strings.NewReader("\n"))
	err := execute(t.Context(), cmd, database, &out)
	if err == nil {
		t.Fatal("recover accepted an empty code")
	}
	if !strings.Contains(err.Error(), "no recovery code") {
		t.Errorf("error = %v, want it to say nothing was given", err)
	}
}

// Recover reads the recovery keyslot from the data directory and writes the
// re-sealed key there when the data directory is not the database's.
func TestRecoverUsesTheDataDirectory(t *testing.T) {
	_, dataDir, code, dek := plantRecoverable(t)
	db := filepath.Join(t.TempDir(), "hub.db")
	if err := os.WriteFile(db, []byte("a database"), 0o600); err != nil {
		t.Fatalf("write database: %v", err)
	}

	host := recoverHost(t, true)
	var out bytes.Buffer
	cmd := newRecoverCommand(host, &out, &out, strings.NewReader(code+"\n"))
	if err := execute(t.Context(), cmd, []string{"--db", db, "--data-dir", dataDir}, &out); err != nil {
		t.Fatalf("recover: %v\n%s", err, out.String())
	}

	sealed, err := os.ReadFile(filepath.Join(dataDir, "hub-dek.cred"))
	if err != nil {
		t.Fatalf("read re-sealed key: %v", err)
	}
	if !bytes.Equal(sealed, append([]byte("SEALED:"), dek...)) {
		t.Errorf("sealed file = %q, want this machine's seal of the recovered DEK", sealed)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(db), "hub-dek.cred")); !os.IsNotExist(err) {
		t.Errorf("recover wrote a key beside the database: %v", err)
	}
}
