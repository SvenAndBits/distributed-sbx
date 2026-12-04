package store

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func TestGenerateFleetCredentialIdentityEncryptionAndReopen(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	ctx := t.Context()
	initial, err := s.FleetInventory(ctx)
	if err != nil || initial.Revision != 0 || len(initial.Credentials) != 0 {
		t.Fatalf("initial inventory: %+v %v", initial, err)
	}
	first, err := s.GenerateFleetCredential(ctx, initial.Revision, "first")
	if err != nil || first.Revision != 1 || len(first.Credentials) != 1 || len(first.Machines) != 0 {
		t.Fatalf("generate: %+v %v", first, err)
	}
	key := first.Credentials[0]
	public, err := sshkeys.PublicKey(key.PublicKey)
	if err != nil || public.Type() != ssh.KeyAlgoED25519 || key.Algorithm != ssh.KeyAlgoED25519 || key.Fingerprint != ssh.FingerprintSHA256(public) || !strings.HasPrefix(key.ID, "flc_") {
		t.Fatalf("generated identity: %+v %v", key, err)
	}
	var sealed string
	if err := s.writer.QueryRowContext(ctx, "SELECT private_key FROM fleet_credentials WHERE id=?", key.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	plain, present, err := s.decryptSecret(sealed)
	if err != nil || !present || sealed == plain || strings.Contains(sealed, "PRIVATE KEY") {
		t.Fatalf("encrypted credential: present=%v err=%v", present, err)
	}
	private, err := ssh.ParseRawPrivateKey([]byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	generated, ok := private.(*ed25519.PrivateKey)
	if !ok {
		t.Fatalf("private key type: %T", private)
	}
	defer clear(*generated)
	signer, err := ssh.NewSignerFromKey(generated)
	if err != nil || !bytes.Equal(signer.PublicKey().Marshal(), public.Marshal()) {
		t.Fatalf("private/public identity mismatch: %v", err)
	}
	encoded, err := json.Marshal(first)
	if err != nil || bytes.Contains(encoded, []byte("PRIVATE KEY")) || bytes.Contains(encoded, []byte(sealed)) {
		t.Fatalf("public inventory leaked credential: %v", err)
	}
	second, err := s.GenerateFleetCredential(ctx, first.Revision, "second")
	if err != nil || second.Revision != 2 || len(second.Credentials) != 2 || second.Credentials[1].Fingerprint == key.Fingerprint || second.Credentials[1].ID == key.ID {
		t.Fatalf("distinct generation: %+v %v", second, err)
	}
	global, err := s.SSHSettings(ctx)
	if err != nil || global.Revision != 0 || len(global.Keys) != 0 {
		t.Fatalf("global SSH settings changed: %+v %v", global, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openAt(t, path)
	actual, err := reopened.FleetInventory(ctx)
	if err != nil || !reflect.DeepEqual(actual, second) {
		t.Fatalf("reopened inventory: %+v %v", actual, err)
	}
	decrypted, present, err := reopened.decryptSecret(sealed)
	if err != nil || !present || decrypted != plain {
		t.Fatalf("reopened encrypted credential: present=%v err=%v", present, err)
	}
}

func TestGenerateFleetCredentialFailedWritesPreserveInventory(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	before, _, _ := fleetFixture(t, s)
	for _, test := range []struct {
		name     string
		revision uint64
		label    string
		want     error
	}{
		{"duplicate", before.Revision, before.Credentials[0].Label, ErrFleetDuplicate},
		{"stale", before.Revision - 1, "stale", ErrStaleRevision},
		{"invalid", before.Revision, " ", sshkeys.ErrInvalidSettings},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := s.GenerateFleetCredential(t.Context(), test.revision, test.label); !errors.Is(err, test.want) {
				t.Fatalf("generation error: %v, want %v", err, test.want)
			}
			after, err := s.FleetInventory(t.Context())
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("failed write changed inventory: %+v %v", after, err)
			}
		})
	}
	path := freshDatabase(t)
	without, err := openTest(t.Context(), path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = without.Close() })
	before, err = without.FleetInventory(t.Context())
	if err != nil || before.Revision != 0 || len(before.Credentials) != 0 || len(before.Machines) != 0 {
		t.Fatalf("no-DEK precondition: %+v %v", before, err)
	}
	if _, err := without.GenerateFleetCredential(t.Context(), before.Revision, "unavailable"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("no-DEK generation: %v", err)
	}
	after, err := without.FleetInventory(t.Context())
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("no-DEK write changed inventory: %+v %v", after, err)
	}
}

func TestFleetSigningGeneratedCredential(t *testing.T) {
	t.Parallel()
	f := newFleetSigningFixture(t)
	inv, err := f.s.FleetInventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	inv, err = f.s.GenerateFleetCredential(t.Context(), inv.Revision, "generated")
	if err != nil {
		t.Fatal(err)
	}
	key := inv.Credentials[1]
	if key.Label != "generated" {
		t.Fatalf("generated credential missing: %+v", inv.Credentials)
	}
	public, err := sshkeys.PublicKey(key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	settings := f.machine.FleetMachineSettings
	settings.CredentialID = key.ID
	inv, err = f.s.SaveFleetMachine(t.Context(), inv.Revision, f.machine.ID, settings)
	if err != nil {
		t.Fatal(err)
	}
	f.data = ssh.Marshal(struct {
		Session               []byte
		Type                  byte
		User, Service, Method string
		Signed                byte
		Algorithm             string
		Key, Host             []byte
	}{f.binding.SessionID, 50, settings.Account, "ssh-connection", "publickey-hostbound-v00@openssh.com", 1, public.Type(), public.Marshal(), f.binding.HostKey})
	pending := f.pending(t)
	if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, "once", fleetSigningLive); err != nil {
		t.Fatal(err)
	}
	sig, request, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, pending.ID, f.binding, f.data, 0)
	if err != nil || sig == nil || request != nil {
		t.Fatalf("generated signing: signature=%v pending=%v err=%v", sig, request, err)
	}
	if err := public.Verify(f.data, sig); err != nil {
		t.Fatalf("verify generated signature: %v", err)
	}
	if _, err := f.s.SetTopicFleetShare(t.Context(), inv.Revision, f.authority.TopicID, f.machine.ID, FleetDeny); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, "", f.binding, f.data, 0); !errors.Is(err, ErrFleetDenied) {
		t.Fatalf("generated credential deny: %v", err)
	}
}

func TestGenerateFleetCredentialStorageFailureRollsBack(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	before, _, _ := fleetFixture(t, s)
	// A real SQLite insert failure occurs after the revision update in the transaction.
	if _, err := s.writer.ExecContext(t.Context(), `CREATE TRIGGER reject_generated_credential BEFORE INSERT ON fleet_credentials BEGIN SELECT RAISE(ABORT, 'credential write failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GenerateFleetCredential(t.Context(), before.Revision, "storage failure"); err == nil {
		t.Fatal("generation succeeded despite the rejecting SQLite trigger")
	}
	after, err := s.FleetInventory(t.Context())
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("storage failure changed inventory: %+v %v", after, err)
	}
}
