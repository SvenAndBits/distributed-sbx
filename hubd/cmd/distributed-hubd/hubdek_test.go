//go:build !darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
)

// The TPM seal and unseal themselves need a TPM and are validated on a machine
// that has one — not in CI, whose runner may not. What is tested
// here without one is everything around them: the orchestration, the refusal, the
// recovery keyslot, and the files. Every systemd-creds call is behind the setup
// package's Sealer seam, and this fake stands in for the hardware.

// fakeSealer is a TPM that never existed: it says whether it is present and, if
// it is, "seals" by prefixing the DEK so a test can recognise its own key coming
// back. The recovery round-trip is proved through the real crypt keyslot, not
// through this fake seal.
type fakeSealer struct {
	present bool
	seals   int
	sealed  [][]byte // the DEK handed to each Seal call
}

const fakeSealPrefix = "SEALED:"

func (f fakeSealer) HasTPM2(context.Context) (bool, error) { return f.present, nil }

func (f *fakeSealer) Seal(_ context.Context, dek []byte) ([]byte, error) {
	f.seals++
	f.sealed = append(f.sealed, append([]byte(nil), dek...))

	return append([]byte(fakeSealPrefix), dek...), nil
}

// recoveryCodePattern matches the grouped base32 GenerateRecoveryPassphrase
// prints, so a test can pluck the one shown out of the setup output.
var recoveryCodePattern = regexp.MustCompile(`\b[A-Z2-7]{8}(?:-[A-Z2-7]+)+\b`)

func TestBootstrapSealsWritesRecoveryAndShowsTheCodeOnce(t *testing.T) {
	dir := t.TempDir()
	sealer := &fakeSealer{present: true}

	var out bytes.Buffer
	wrapped, err := bootstrapHubDEK(context.Background(), sealer, dir, &out)
	if err != nil {
		t.Fatalf("bootstrapHubDEK: %v\n%s", err, out.String())
	}

	if wrapped != filepath.Join(dir, wrappedDEKFile) {
		t.Errorf("wrapped path = %q", wrapped)
	}
	sealedFile, err := os.ReadFile(wrapped)
	if err != nil {
		t.Fatalf("read sealed key: %v", err)
	}
	if sealer.seals != 1 {
		t.Fatalf("sealed %d times, want once", sealer.seals)
	}
	dek := bytes.TrimPrefix(sealedFile, []byte(fakeSealPrefix))
	if len(dek) != crypt.DEKSize {
		t.Fatalf("sealed a %d-byte key, want %d", len(dek), crypt.DEKSize)
	}

	// The recovery code is shown exactly once, and the plaintext DEK never
	// reaches the output at all.
	code := recoveryCodePattern.FindString(out.String())
	if code == "" {
		t.Fatalf("no recovery code shown in:\n%s", out.String())
	}
	if n := len(recoveryCodePattern.FindAllString(out.String(), -1)); n != 1 {
		t.Errorf("recovery code shown %d times, want once", n)
	}
	if bytes.Contains(out.Bytes(), dek) {
		t.Error("the plaintext DEK reached the output")
	}

	// The recovery blob opens the same DEK the TPM sealed: the keyslot is a
	// second wrap of one key, not a wrap of some other bytes.
	raw, err := os.ReadFile(filepath.Join(dir, recoveryFile))
	if err != nil {
		t.Fatalf("read recovery blob: %v", err)
	}
	blob, err := crypt.ParseRecoveryBlob(raw)
	if err != nil {
		t.Fatalf("parse recovery blob: %v", err)
	}
	recovered, err := crypt.UnwrapRecovery(blob, code)
	if err != nil {
		t.Fatalf("the shown code does not open the recovery blob: %v", err)
	}
	if !bytes.Equal(recovered, dek) {
		t.Error("the recovery keyslot and the TPM seal hold different keys")
	}

	// Neither file is left group- or world-readable.
	for _, name := range []string{wrappedDEKFile, recoveryFile} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is mode %o, want no group/other bits", name, info.Mode().Perm())
		}
	}
}

func TestBootstrapRefusesAHostWithNoTPM2(t *testing.T) {
	dir := t.TempDir()
	sealer := &fakeSealer{present: false}

	var out bytes.Buffer
	_, err := bootstrapHubDEK(context.Background(), sealer, dir, &out)
	if !errors.Is(err, errNoTPM2) {
		t.Fatalf("bootstrapHubDEK = %v, want errNoTPM2", err)
	}

	if sealer.seals != 0 {
		t.Error("sealed on a host with no TPM2")
	}
	for _, name := range []string{wrappedDEKFile, recoveryFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was written despite the refusal", name)
		}
	}
}

// A second setup must not mint a fresh DEK over the sealed one: that would orphan
// every secret already encrypted under the old key.
func TestBootstrapLeavesAnAlreadySealedKeyAlone(t *testing.T) {
	dir := t.TempDir()
	existing := []byte("an existing sealed key")
	if err := os.WriteFile(filepath.Join(dir, wrappedDEKFile), existing, 0o600); err != nil {
		t.Fatalf("plant an existing key: %v", err)
	}
	sealer := &fakeSealer{present: true}

	var out bytes.Buffer
	if _, err := bootstrapHubDEK(context.Background(), sealer, dir, &out); err != nil {
		t.Fatalf("bootstrapHubDEK: %v", err)
	}

	if sealer.seals != 0 {
		t.Error("re-sealed over an existing key")
	}
	again, err := os.ReadFile(filepath.Join(dir, wrappedDEKFile))
	if err != nil {
		t.Fatalf("read the key back: %v", err)
	}
	if !bytes.Equal(again, existing) {
		t.Error("the existing sealed key was overwritten")
	}
	if !strings.Contains(out.String(), "already bootstrapped") {
		t.Errorf("said %q, want it to announce the skip", out.String())
	}
}

func TestRecoverHubDEKRefusesAHostWithNoTPM2(t *testing.T) {
	dir := t.TempDir()

	dek, _ := crypt.NewDEK()
	code, _ := crypt.GenerateRecoveryPassphrase()
	blob, _ := crypt.WrapRecovery(dek, code)
	marshalled, _ := blob.Marshal()
	if err := os.WriteFile(filepath.Join(dir, recoveryFile), marshalled, 0o600); err != nil {
		t.Fatalf("write recovery blob: %v", err)
	}
	old := []byte("old machine's seal")
	if err := os.WriteFile(filepath.Join(dir, wrappedDEKFile), old, 0o600); err != nil {
		t.Fatalf("write old seal: %v", err)
	}

	var out bytes.Buffer
	_, err := recoverHubDEK(context.Background(), &fakeSealer{present: false}, dir, code, &out)
	if !errors.Is(err, errNoTPM2) {
		t.Fatalf("recoverHubDEK = %v, want errNoTPM2", err)
	}
	again, _ := os.ReadFile(filepath.Join(dir, wrappedDEKFile))
	if !bytes.Equal(again, old) {
		t.Error("the sealed file was rewritten when there was no TPM to seal to")
	}
}

// Setup on Linux with a database configured seals a DEK to the TPM, writes the
// recovery keyslot beside the database, points the unit at the sealed key, and
// reloads systemd before the unit is enabled.
func TestHubSetupBootstrapsEncryption(t *testing.T) {
	m := newMachine(t)
	m.host.Sealer = &fakeSealer{present: true}

	dbDir := t.TempDir()
	db := filepath.Join(dbDir, "hub.db")

	var out bytes.Buffer
	err := runSetupHub(t.Context(), "", map[string]string{
		"DISTRIBUTED_ORIGINS":    appOrigin,
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
		"DISTRIBUTED_DB":         db,
	}, m.host, &out)
	if err != nil {
		t.Fatalf("runSetupHub: %v\n%s", err, out.String())
	}

	// The sealed key and the recovery blob land beside the database.
	sealed, err := os.ReadFile(filepath.Join(dbDir, "hub-dek.cred"))
	if err != nil {
		t.Fatalf("no sealed key beside the database: %v", err)
	}
	if !strings.HasPrefix(string(sealed), "SEALED:") {
		t.Errorf("sealed key = %q, want it sealed by the fake", sealed)
	}
	if _, err := os.Stat(filepath.Join(dbDir, "hub-dek.recovery.json")); err != nil {
		t.Errorf("no recovery keyslot beside the database: %v", err)
	}

	// The unit is pointed at the sealed key through a drop-in.
	dropin := filepath.Join(m.host.Root, "etc", "systemd", "system",
		"distributed-hubd.service.d", "hub-dek.conf")
	content, err := os.ReadFile(dropin)
	if err != nil {
		t.Fatalf("no credential drop-in: %v", err)
	}
	if !strings.Contains(string(content), "LoadCredentialEncrypted=hub-dek:"+
		filepath.Join(dbDir, "hub-dek.cred")) {
		t.Errorf("drop-in = %q, want it to load the sealed key", content)
	}

	// The recovery code is shown.
	if !strings.Contains(out.String(), "recovery code") {
		t.Errorf("said %q, want it to show a recovery code", out.String())
	}

	// systemd is reloaded, then the unit enabled — in that order, so the drop-in
	// is in force when the hub comes up.
	var reload, enable int
	for i, ran := range m.changes() {
		joined := strings.Join(ran, " ")
		switch {
		case strings.Contains(joined, "daemon-reload"):
			reload = i + 1
		case strings.Contains(joined, "enable --now"):
			enable = i + 1
		}
	}
	if reload == 0 || enable == 0 || reload > enable {
		t.Errorf("changes were %v, want a daemon-reload before enable --now", m.changes())
	}
}

// Without a database there is nowhere to put the sealed key, so encryption is not
// bootstrapped and the operator is told rather than left thinking it was.
func TestHubSetupWithoutADatabaseSaysEncryptionIsNotBootstrapped(t *testing.T) {
	m := newMachine(t)
	m.host.Sealer = &fakeSealer{present: true}

	var out bytes.Buffer
	if err := runSetupHub(t.Context(), "", map[string]string{
		"DISTRIBUTED_ORIGINS": appOrigin,
	}, m.host, &out); err != nil {
		t.Fatalf("runSetupHub: %v\n%s", err, out.String())
	}

	if !strings.Contains(out.String(), "encryption was not bootstrapped") {
		t.Errorf("said %q, want it to say encryption was not bootstrapped", out.String())
	}
}

// A data directory apart from the database's directory holds the key files:
// setup seals them there and points the unit at them, and the hub starts on
// it. The database's directory receives none of them.
func TestADataDirectoryHoldsTheKeyFiles(t *testing.T) {
	m := newMachine(t)
	m.host.Sealer = &fakeSealer{present: true}

	dbDir := t.TempDir()
	db := filepath.Join(dbDir, "hub.db")
	dataDir := t.TempDir()

	var out bytes.Buffer
	if err := runSetupHub(t.Context(), "", map[string]string{
		"DISTRIBUTED_ORIGINS":    appOrigin,
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
		"DISTRIBUTED_DB":         db,
		"DISTRIBUTED_DATA_DIR":   dataDir,
	}, m.host, &out); err != nil {
		t.Fatalf("runSetupHub: %v\n%s", err, out.String())
	}

	for _, name := range []string{wrappedDEKFile, recoveryFile} {
		if _, err := os.Stat(filepath.Join(dataDir, name)); err != nil {
			t.Errorf("no %s in the data directory: %v", name, err)
		}
	}
	dropin := filepath.Join(m.host.Root, "etc", "systemd", "system",
		"distributed-hubd.service.d", "hub-dek.conf")
	content, err := os.ReadFile(dropin)
	if err != nil {
		t.Fatalf("no credential drop-in: %v", err)
	}
	if !strings.Contains(string(content), "LoadCredentialEncrypted=hub-dek:"+filepath.Join(dataDir, wrappedDEKFile)) {
		t.Errorf("drop-in = %q, want it to load the sealed key from the data directory", content)
	}

	h := start(t, []string{"--db", db}, "--data-dir", dataDir)
	if !strings.Contains(h.said, "data directory "+dataDir) {
		t.Errorf("the hub said %q, want it to name its data directory", h.said)
	}
	h.shutDown()

	if _, err := os.Stat(db); err != nil {
		t.Errorf("no database at %s: %v", db, err)
	}
	entries, err := os.ReadDir(dbDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		switch name := entry.Name(); name {
		case wrappedDEKFile, recoveryFile:
			t.Errorf("%s is in the database's directory, want it in the data directory", name)
		}
	}
}
