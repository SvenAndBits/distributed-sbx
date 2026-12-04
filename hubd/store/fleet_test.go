package store

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func TestFleetMachineLabelsRoundTripAndCollisions(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	snapshot, settings, _ := fleetFixture(t, s)
	id := snapshot.Machines[0].ID
	settings.Aliases = []string{" DB ", "Primary database"}
	settings.Description = "Production database"
	snapshot, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, id, settings)
	if err != nil {
		t.Fatal(err)
	}
	read, err := s.FleetInventory(t.Context())
	if err != nil || !slices.Equal(read.Machines[0].Aliases, []string{"DB", "Primary database"}) || read.Machines[0].Description != settings.Description {
		t.Fatalf("labels: %+v, %v", read, err)
	}
	for _, tc := range []struct {
		name    string
		aliases []string
		want    error
	}{
		{"secondary", []string{"PRODUCTION"}, ErrFleetAliasCollision},
		{"secondary", []string{"db"}, ErrFleetAliasCollision},
		{"dB", nil, ErrFleetAliasCollision},
		{"production", nil, ErrFleetDuplicate},
	} {
		input := settings
		input.Name, input.Aliases = tc.name, tc.aliases
		_, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, "", input)
		if !errors.Is(err, tc.want) || (errors.Is(err, ErrFleetAliasCollision) && !strings.Contains(err.Error(), "production")) {
			t.Fatalf("create %+v: %v", tc, err)
		}
	}
	second := settings
	second.Name, second.Aliases = "secondary", []string{"Replica"}
	snapshot, err = s.SaveFleetMachine(t.Context(), snapshot.Revision, "", second)
	if err != nil {
		t.Fatal(err)
	}
	settings.Name = "rEPLICA"
	if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, id, settings); !errors.Is(err, ErrFleetAliasCollision) || !strings.Contains(err.Error(), "secondary") {
		t.Fatalf("rename against alias: %v", err)
	}
	settings.Name, settings.Aliases = "PRODUCTION", nil
	if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, "", settings); err != nil {
		t.Fatalf("names retain exact-match uniqueness: %v", err)
	}
}

func TestFleetMachineLabelValidation(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	snapshot, settings, _ := fleetFixture(t, s)
	for _, tc := range []struct {
		name        string
		aliases     []string
		description string
		want        error
		message     string
	}{
		{"own name", []string{"PRODUCTION"}, "", ErrFleetAliasCollision, "production"},
		{"duplicate", []string{"DB", "db"}, "", ErrFleetAliasCollision, "production"},
		{"empty", []string{"  "}, "", ErrFleetLabelsInvalid, fmt.Sprint(FleetAliasBytesLimit)},
		{"alias bytes", []string{strings.Repeat("a", FleetAliasBytesLimit+1)}, "", ErrFleetLabelsInvalid, fmt.Sprint(FleetAliasBytesLimit)},
		{"alias count", make([]string, FleetAliasCountLimit+1), "", ErrFleetLabelsInvalid, fmt.Sprint(FleetAliasCountLimit)},
		{"alias newline", []string{"db\n"}, "", ErrFleetLabelsInvalid, "control"},
		{"alias control", []string{"db\x00"}, "", ErrFleetLabelsInvalid, "control"},
		{"description bytes", nil, strings.Repeat("a", FleetDescriptionBytesLimit+1), ErrFleetLabelsInvalid, fmt.Sprint(FleetDescriptionBytesLimit)},
		{"description newline", nil, "one\ntwo", ErrFleetLabelsInvalid, "control"},
		{"description control", nil, "one\x7f", ErrFleetLabelsInvalid, "control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := settings
			input.Aliases, input.Description = tc.aliases, tc.description
			if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, snapshot.Machines[0].ID, input); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("validation: %v, want %v containing %q", err, tc.want, tc.message)
			}
		})
	}
	settings.Aliases = make([]string, FleetAliasCountLimit)
	for i := range settings.Aliases {
		settings.Aliases[i] = fmt.Sprintf("%0*d", FleetAliasBytesLimit, i)
	}
	settings.Description = strings.Repeat("a", FleetDescriptionBytesLimit)
	if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, snapshot.Machines[0].ID, settings); err != nil {
		t.Fatalf("exact caps: %v", err)
	}
}

func TestFleetMachineOnlyNonLabelEditsClearAccess(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"aliases", "description", "unchanged", "node order", "name", "endpoint", "port", "account", "credential", "host key", "nodes"} {
		t.Run(field, func(t *testing.T) {
			s, _ := open(t)
			snapshot, settings, node := fleetFixture(t, s)
			otherNode := enrol(t, s, "Second node").Node.ID
			settings.NodeIDs = []string{node, otherNode}
			id := snapshot.Machines[0].ID
			var err error
			snapshot, err = s.SaveFleetMachine(t.Context(), snapshot.Revision, id, settings)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.CreateTopicLifecycle(t.Context(), Topic{ID: "labels-topic", NodeID: node, Name: "Labels", Dir: "/work"}, "labels-prepare", ExecutionProfile{}); err != nil {
				t.Fatal(err)
			}
			snapshot, err = s.SetTopicFleetShare(t.Context(), snapshot.Revision, "labels-topic", id, FleetApproval)
			if err != nil {
				t.Fatal(err)
			}
			fleetAccessFixture(t, s, "labels-topic", id, node)
			keep := false
			switch field {
			case "aliases":
				settings.Aliases = []string{"database"}
				keep = true
			case "description":
				settings.Description = "Primary"
				keep = true
			case "unchanged":
				keep = true
			case "node order":
				slices.Reverse(settings.NodeIDs)
				keep = true
			case "name":
				settings.Name = "renamed"
			case "endpoint":
				settings.Endpoint = "example.com"
			case "port":
				settings.Port = 2222
			case "account":
				settings.Account = "other"
			case "credential":
				snapshot, err = s.GenerateFleetCredential(t.Context(), snapshot.Revision, "Other credential")
				if err != nil {
					t.Fatal(err)
				}
				for _, credential := range snapshot.Credentials {
					if credential.ID != settings.CredentialID {
						settings.CredentialID = credential.ID
						break
					}
				}
			case "host key":
				signer, err := ssh.ParsePrivateKey(sshTestMaterial(t))
				if err != nil {
					t.Fatal(err)
				}
				settings.HostKey = string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
			case "nodes":
				settings.NodeIDs = []string{node}
			}
			if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, id, settings); err != nil {
				t.Fatal(err)
			}
			want := 0
			if keep {
				want = 1
			}
			assertFleetAccess(t, s, "labels-topic", id, want, want)
		})
	}
}

func fleetFixture(t *testing.T, s *Store) (FleetSnapshot, FleetMachineSettings, string) {
	t.Helper()
	nodeID := enrol(t, s, "Fleet executor").Node.ID
	snapshot, err := s.ImportFleetCredential(t.Context(), 0, "Fleet credential", sshTestMaterial(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	material := sshTestMaterial(t)
	signer, err := ssh.ParsePrivateKey(material)
	if err != nil {
		t.Fatal(err)
	}
	settings := FleetMachineSettings{Name: "production", Endpoint: "2001:db8::1", Port: 22, Account: "deploy", CredentialID: snapshot.Credentials[0].ID, HostKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey())), NodeIDs: []string{nodeID}}
	snapshot, err = s.SaveFleetMachine(t.Context(), snapshot.Revision, "", settings)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, snapshot.Machines[0].FleetMachineSettings, nodeID
}

func fleetAccessFixture(t *testing.T, s *Store, topicID, machineID, nodeID string) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO fleet_pending_requests (id,topic_id,machine_id,node_id,connection_id,expires_at) VALUES (?,?,?,?,?,?)`, topicID+machineID, topicID, machineID, nodeID, "connection", "2099-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO fleet_permits (topic_id,machine_id,kind) VALUES (?,?,'topic')`, topicID, machineID); err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, topicID, machineID, 1, 1)
}

func assertFleetAccess(t *testing.T, s *Store, topicID, machineID string, requests, permits int) {
	t.Helper()
	var actualRequests, actualPermits int
	if err := s.writer.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM fleet_pending_requests WHERE topic_id=? AND machine_id=?), (SELECT count(*) FROM fleet_permits WHERE topic_id=? AND machine_id=?)`, topicID, machineID, topicID, machineID).Scan(&actualRequests, &actualPermits); err != nil {
		t.Fatal(err)
	}
	if actualRequests != requests || actualPermits != permits {
		t.Fatalf("Fleet access %s/%s: requests=%d permits=%d, want %d/%d", topicID, machineID, actualRequests, actualPermits, requests, permits)
	}
}

func TestFleetInventoryCRUDRevisionsAndEncryption(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	initial, err := s.FleetInventory(ctx)
	if err != nil || initial.Revision != 0 || len(initial.Machines) != 0 || len(initial.Credentials) != 0 {
		t.Fatalf("initial inventory: %+v %v", initial, err)
	}
	snapshot, settings, nodeID := fleetFixture(t, s)
	machineID := snapshot.Machines[0].ID
	if snapshot.Revision != 2 || snapshot.Machines[0].HostKey != settings.HostKey || !reflect.DeepEqual(snapshot.Machines[0].NodeIDs, []string{nodeID}) {
		t.Fatalf("created inventory: %+v", snapshot)
	}
	var sealed string
	if err := s.writer.QueryRowContext(ctx, "SELECT private_key FROM fleet_credentials WHERE id=?", settings.CredentialID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "PRIVATE KEY") {
		t.Fatal("plaintext Fleet credential")
	}
	plaintext, present, err := s.decryptSecret(sealed)
	if err != nil || !present {
		t.Fatalf("decrypt credential: %v present=%v", err, present)
	}
	if _, err := ssh.ParsePrivateKey([]byte(plaintext)); err != nil {
		t.Fatal(err)
	}
	public, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(public, []byte(sealed)) || bytes.Contains(public, []byte("PRIVATE KEY")) {
		t.Fatal("Fleet snapshot leaked private material")
	}
	global, err := s.SSHSettings(ctx)
	if err != nil || global.Revision != 0 || len(global.Keys) != 0 {
		t.Fatalf("Fleet changed Git settings: %+v %v", global, err)
	}
	if _, err := s.SaveFleetMachine(ctx, 0, machineID, settings); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale update: %v", err)
	}
	if _, err := s.SaveFleetMachine(ctx, snapshot.Revision, "", settings); !errors.Is(err, ErrFleetDuplicate) {
		t.Fatalf("duplicate machine: %v", err)
	}
	if _, err := s.DeleteFleetCredential(ctx, snapshot.Revision, settings.CredentialID); !errors.Is(err, ErrFleetCredentialUsed) {
		t.Fatalf("used credential: %v", err)
	}
	settings.Name, settings.Endpoint, settings.Port, settings.Account, settings.NodeIDs = "renamed", "host.example.test", 65535, "remote-user", nil
	updated, err := s.SaveFleetMachine(ctx, snapshot.Revision, machineID, settings)
	if err != nil || updated.Revision != snapshot.Revision+1 || updated.Machines[0].Name != "renamed" || len(updated.Machines[0].NodeIDs) != 0 {
		t.Fatalf("update: %+v %v", updated, err)
	}
	deleted, err := s.DeleteFleetMachine(ctx, updated.Revision, machineID)
	if err != nil || len(deleted.Machines) != 0 || len(deleted.Credentials) != 1 {
		t.Fatalf("delete machine: %+v %v", deleted, err)
	}
	deleted, err = s.DeleteFleetCredential(ctx, deleted.Revision, settings.CredentialID)
	if err != nil || len(deleted.Credentials) != 0 {
		t.Fatalf("delete credential: %+v %v", deleted, err)
	}
	if _, err := s.DeleteFleetMachine(ctx, deleted.Revision, machineID); !errors.Is(err, ErrFleetNotFound) {
		t.Fatalf("delete absent machine: %v", err)
	}
	if _, err := s.DeleteFleetCredential(ctx, deleted.Revision, settings.CredentialID); !errors.Is(err, ErrFleetNotFound) {
		t.Fatalf("delete absent credential: %v", err)
	}
	if _, err := s.SaveFleetMachine(ctx, deleted.Revision, machineID, settings); !errors.Is(err, ErrFleetNotFound) {
		t.Fatalf("save absent credential: %v", err)
	}
	current, err := s.FleetInventory(ctx)
	if err != nil || current.Revision != deleted.Revision {
		t.Fatalf("failed writes advanced revision: %+v %v", current, err)
	}
}

func TestFleetKeyExclusionBothDirectionsAndConnections(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	other := openAt(t, path)
	ctx := t.Context()
	material := sshTestMaterial(t)
	fleet, err := s.ImportFleetCredential(ctx, 0, "Fleet", material, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.ImportSSHKey(ctx, 0, "global", material, nil); !errors.Is(err, ErrSSHDuplicate) {
		t.Fatalf("Fleet -> global: %v", err)
	}
	if _, err := other.ImportFleetCredential(ctx, fleet.Revision, "other Fleet", material, nil); !errors.Is(err, ErrFleetDuplicate) {
		t.Fatalf("Fleet duplicate: %v", err)
	}
	material = sshTestMaterial(t)
	global := importSSH(t, other, 0, material)
	if _, err := s.ImportFleetCredential(ctx, fleet.Revision, "global identity", material, nil); !errors.Is(err, ErrFleetDuplicate) {
		t.Fatalf("global -> Fleet: %v", err)
	}
	if _, err := s.ImportFleetCredential(ctx, fleet.Revision, "Fleet", sshTestMaterial(t), nil); !errors.Is(err, ErrFleetDuplicate) {
		t.Fatalf("duplicate credential name: %v", err)
	}
	material = sshTestMaterial(t)
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		_, err := s.ImportFleetCredential(ctx, fleet.Revision, "racing Fleet", material, nil)
		results <- err
	}()
	go func() {
		<-start
		_, err := other.ImportSSHKey(ctx, global.Revision, "racing global", material, nil)
		results <- err
	}()
	close(start)
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("concurrent key exclusion: %v / %v", a, b)
	}
	loser := a
	if loser == nil {
		loser = b
	}
	if !errors.Is(loser, ErrFleetDuplicate) && !errors.Is(loser, ErrSSHDuplicate) {
		t.Fatalf("concurrent exclusion error: %v", loser)
	}
}

func TestFleetAssignmentAndCredentialDeletionRevisions(t *testing.T) {
	t.Parallel()
	for _, concurrent := range []bool{false, true} {
		name := "assignment then stale deletion"
		if concurrent {
			name = "separate connections race"
		}
		t.Run(name, func(t *testing.T) {
			path := freshDatabase(t)
			s := openAt(t, path)
			other := openAt(t, path)
			ctx := t.Context()
			before, err := s.GenerateFleetCredential(ctx, 0, "unused")
			if err != nil {
				t.Fatal(err)
			}
			id := before.Credentials[0].ID
			host, err := ssh.ParsePrivateKey(sshTestMaterial(t))
			if err != nil {
				t.Fatal(err)
			}
			settings := FleetMachineSettings{Name: "unshared", Endpoint: "192.0.2.25", Port: 22, Account: "operator", CredentialID: id, HostKey: string(ssh.MarshalAuthorizedKey(host.PublicKey()))}
			assign := func() error {
				_, err := s.SaveFleetMachine(ctx, before.Revision, "", settings)
				return err
			}
			remove := func() error {
				_, err := other.DeleteFleetCredential(ctx, before.Revision, id)
				return err
			}
			if concurrent {
				start := make(chan struct{})
				ready := make(chan struct{}, 2)
				results := make(chan error, 2)
				for _, write := range []func() error{assign, remove} {
					go func() {
						ready <- struct{}{}
						<-start
						results <- write()
					}()
				}
				<-ready
				<-ready
				close(start)
				first, second := <-results, <-results
				if (first == nil) == (second == nil) {
					t.Fatalf("exactly one write must succeed: %v / %v", first, second)
				}
				loser := first
				if loser == nil {
					loser = second
				}
				if !errors.Is(loser, ErrStaleRevision) {
					t.Fatalf("losing write must be stale: %v", loser)
				}
			} else {
				if err := assign(); err != nil {
					t.Fatal(err)
				}
				if err := remove(); !errors.Is(err, ErrStaleRevision) {
					t.Fatalf("deletion after assignment must be stale: %v", err)
				}
			}
			after, err := other.FleetInventory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if after.Revision != before.Revision+1 {
				t.Fatalf("revision = %d, want %d", after.Revision, before.Revision+1)
			}
			if len(after.Credentials) == 0 {
				if !concurrent || len(after.Machines) != 0 {
					t.Fatalf("deleted credential has machine references: %+v", after)
				}
			} else if len(after.Credentials) != 1 || len(after.Machines) != 1 || after.Machines[0].CredentialID != id {
				t.Fatalf("assignment or credential was lost: %+v", after)
			}
		})
	}
}

func TestFleetImportsRSAECDSAAndEncryptedKeys(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		material   []byte
		passphrase []byte
	}{
		{"RSA", fleetPEM(t, rsaKey), nil},
		{"ECDSA", fleetPEM(t, ecdsaKey), nil},
		{"encrypted", fleetEncryptedPEM(t, ecdsaKey), []byte("test passphrase")},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _ := open(t)
			snapshot, err := s.ImportFleetCredential(t.Context(), 0, test.name, test.material, test.passphrase)
			if err != nil || len(snapshot.Credentials) != 1 {
				t.Fatalf("import: %+v %v", snapshot, err)
			}
			var sealed string
			if err := s.writer.QueryRowContext(t.Context(), "SELECT private_key FROM fleet_credentials").Scan(&sealed); err != nil {
				t.Fatal(err)
			}
			plain, present, err := s.decryptSecret(sealed)
			if err != nil || !present {
				t.Fatalf("open credential: %v", err)
			}
			if _, err := ssh.ParsePrivateKey([]byte(plain)); err != nil {
				t.Fatalf("stored material still requires passphrase: %v", err)
			}
		})
	}
}

func fleetPEM(t *testing.T, key crypto.Signer) []byte {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func fleetEncryptedPEM(t *testing.T, key crypto.Signer) []byte {
	t.Helper()
	block, err := ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte("test passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func TestFleetMachineValidationAndReferenceRollback(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	snapshot, settings, _ := fleetFixture(t, s)
	for _, test := range []struct {
		name   string
		change func(*FleetMachineSettings)
	}{
		{"empty name", func(m *FleetMachineSettings) { m.Name = "" }},
		{"control name", func(m *FleetMachineSettings) { m.Name = "bad\nname" }},
		{"space name", func(m *FleetMachineSettings) { m.Name = " bad" }},
		{"port zero", func(m *FleetMachineSettings) { m.Port = 0 }},
		{"port high", func(m *FleetMachineSettings) { m.Port = 65536 }},
		{"CIDR", func(m *FleetMachineSettings) { m.Endpoint = "10.0.0.0/8" }},
		{"scope", func(m *FleetMachineSettings) { m.Endpoint = "fe80::1%eth0" }},
		{"bad IP", func(m *FleetMachineSettings) { m.Endpoint = "999.1.1.1" }},
		{"bracketed IP", func(m *FleetMachineSettings) { m.Endpoint = "[::1]" }},
		{"proxy", func(m *FleetMachineSettings) { m.Endpoint = "host\nProxyCommand evil" }},
		{"URL", func(m *FleetMachineSettings) { m.Endpoint = "ssh://host" }},
		{"empty account", func(m *FleetMachineSettings) { m.Account = "" }},
		{"option account", func(m *FleetMachineSettings) { m.Account = "-o" }},
		{"account injection", func(m *FleetMachineSettings) { m.Account = "a\nb" }},
		{"host keys", func(m *FleetMachineSettings) { m.HostKey += "\n" + m.HostKey }},
		{"host options", func(m *FleetMachineSettings) { m.HostKey = "restrict " + m.HostKey }},
		{"missing key", func(m *FleetMachineSettings) { m.HostKey = "" }},
		{"missing credential", func(m *FleetMachineSettings) { m.CredentialID = "absent" }},
		{"missing node", func(m *FleetMachineSettings) { m.NodeIDs = []string{"absent"} }},
		{"duplicate node", func(m *FleetMachineSettings) { m.NodeIDs = append(m.NodeIDs, m.NodeIDs[0]) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := settings
			test.change(&input)
			if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, snapshot.Machines[0].ID, input); err == nil {
				t.Fatal("invalid machine accepted")
			}
		})
	}
	for _, endpoint := range []string{"localhost.test", "example.test", "127.0.0.1", "::1"} {
		input := settings
		input.Name, input.Endpoint = endpoint, endpoint
		var err error
		snapshot, err = s.SaveFleetMachine(t.Context(), snapshot.Revision, "", input)
		if err != nil {
			t.Fatalf("valid endpoint %s: %v", endpoint, err)
		}
	}
	// Duplicate host pins are intentionally permitted for distinct machines.
	if len(snapshot.Machines) != 5 {
		t.Fatalf("machine count: %d", len(snapshot.Machines))
	}
	input := settings
	if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, "missing", input); !errors.Is(err, ErrFleetNotFound) && !errors.Is(err, ErrFleetDuplicate) {
		t.Fatalf("missing machine: %v", err)
	}
	current, err := s.FleetInventory(t.Context())
	if err != nil || current.Revision != snapshot.Revision {
		t.Fatalf("validation changed revision: %+v %v", current, err)
	}
}

func TestFleetSharesIsolationInvalidationAndDelete(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	snapshot, settings, nodeID := fleetFixture(t, s)
	machineID := snapshot.Machines[0].ID
	createUserTopic(t, s, nodeID, "topic-a")
	createUserTopic(t, s, nodeID, "topic-b")
	_, shares, err := s.TopicFleetShares(ctx, "topic-a")
	if err != nil || len(shares) != 0 {
		t.Fatalf("missing share must deny: %+v %v", shares, err)
	}
	for _, topic := range []string{"topic-a", "topic-b"} {
		snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, topic, machineID, FleetApproval)
		if err != nil {
			t.Fatal(err)
		}
		fleetAccessFixture(t, s, topic, machineID, nodeID)
	}
	if _, err := s.SetTopicFleetShare(ctx, 0, "topic-a", machineID, FleetDeny); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale share: %v", err)
	}
	if _, err := s.SetTopicFleetShare(ctx, snapshot.Revision, "topic-a", machineID, "invalid"); err == nil {
		t.Fatal("invalid policy accepted")
	}
	if _, err := s.SetTopicFleetShare(ctx, snapshot.Revision, "absent", machineID, FleetAllow); !errors.Is(err, ErrFleetNotFound) {
		t.Fatalf("absent topic: %v", err)
	}
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "topic-a", machineID, FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic-a", machineID, 1, 1)
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "topic-a", machineID, FleetDeny)
	if err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic-a", machineID, 1, 0)
	assertFleetAccess(t, s, "topic-b", machineID, 1, 1)
	_, shares, err = s.TopicFleetShares(ctx, "topic-b")
	if err != nil || len(shares) != 1 || shares[0].Policy != FleetApproval {
		t.Fatalf("independent share: %+v %v", shares, err)
	}
	settings.Name = "edited"
	snapshot, err = s.SaveFleetMachine(ctx, snapshot.Revision, machineID, settings)
	if err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic-a", machineID, 0, 0)
	assertFleetAccess(t, s, "topic-b", machineID, 0, 0)
	_, shares, err = s.TopicFleetShares(ctx, "topic-a")
	if err != nil || len(shares) != 1 || shares[0].Policy != FleetDeny {
		t.Fatalf("edit lost share: %+v %v", shares, err)
	}
	fleetAccessFixture(t, s, "topic-b", machineID, nodeID)
	if deleted, err := s.ForgetTopic(ctx, "topic-b", nodeID); err != nil || !deleted {
		t.Fatalf("delete topic: %v %v", deleted, err)
	}
	assertFleetAccess(t, s, "topic-b", machineID, 0, 0)
	if _, _, err := s.TopicFleetShares(ctx, "topic-b"); !errors.Is(err, ErrFleetNotFound) {
		t.Fatalf("deleted topic: %v", err)
	}
	snapshot, err = s.DeleteFleetMachine(ctx, snapshot.Revision, machineID)
	if err != nil {
		t.Fatal(err)
	}
	_, shares, err = s.TopicFleetShares(ctx, "topic-a")
	if err != nil || len(shares) != 0 {
		t.Fatalf("delete machine left shares: %+v %v", shares, err)
	}
	var links int
	if err := s.writer.QueryRowContext(ctx, "SELECT count(*) FROM fleet_machine_nodes").Scan(&links); err != nil || links != 0 {
		t.Fatalf("remaining links=%d %v", links, err)
	}
	if len(snapshot.Credentials) != 1 {
		t.Fatal("machine deletion removed reusable credential")
	}
}

func TestFleetLifecycleClearingAndStop(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	snapshot, _, nodeID := fleetFixture(t, s)
	machineID := snapshot.Machines[0].ID
	created, err := s.CreateTopicLifecycle(ctx, Topic{ID: "topic", NodeID: nodeID, Name: "topic", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api"}, "op", ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	makeReady(t, s, created.TopicID, "op")
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "topic", machineID, FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	fleetAccessFixture(t, s, "topic", machineID, nodeID)
	yes := true
	if _, err := s.SetTopicView(ctx, nodeID, "topic", TopicViewPatch{Stopped: &yes}); err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic", machineID, 1, 1)
	if _, err := s.SetTopicView(ctx, nodeID, "topic", TopicViewPatch{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic", machineID, 0, 0)
	no := false
	if _, err := s.SetTopicView(ctx, nodeID, "topic", TopicViewPatch{Archived: &no}); err != nil {
		t.Fatal(err)
	}
	// A failed preparation also clears approvals.
	if _, err := s.CreateTopicLifecycle(ctx, Topic{ID: "failing", NodeID: nodeID, Name: "failing", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api"}, "failing-op", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "failing", machineID, FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	fleetAccessFixture(t, s, "failing", machineID, nodeID)
	if _, err := s.AbandonLifecycleOperation(ctx, "failing", "failing-op", lifecycle.Failure{}); err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "failing", machineID, 0, 0)
	_, shares, err := s.TopicFleetShares(ctx, "topic")
	if err != nil || len(shares) != 1 || shares[0].Policy != FleetApproval {
		t.Fatalf("lifecycle lost share: %+v %v", shares, err)
	}
}

func TestFleetPublicInventoryWithoutEncryptionKeyAndReopen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fleet.db")
	s := openAt(t, path)
	before, _, _ := fleetFixture(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openTest(t.Context(), path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	after, err := s.FleetInventory(t.Context())
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("reopened inventory: %+v %v", after, err)
	}
	if _, err := s.ImportFleetCredential(t.Context(), after.Revision, "another", sshTestMaterial(t), nil); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("missing encryption key: %v", err)
	}
}

func TestRenameFleetCredentialAtomicLabels(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	before, _, _ := fleetFixture(t, s)
	id := before.Credentials[0].ID
	before, err := s.GenerateFleetCredential(t.Context(), before.Revision, "Other")
	if err != nil {
		t.Fatal(err)
	}
	var material []byte
	if err := s.writer.QueryRowContext(t.Context(), "SELECT private_key FROM fleet_credentials WHERE id=?", id).Scan(&material); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{" Renamed ", " Renamed "} {
		after, err := s.RenameFleetCredential(t.Context(), before.Revision, id, label)
		if err != nil {
			t.Fatal(err)
		}
		if after.Revision != before.Revision+1 {
			t.Fatalf("revision: %d", after.Revision)
		}
		want := before
		want.Credentials = slices.Clone(before.Credentials)
		want.Revision++
		for i := range want.Credentials {
			if want.Credentials[i].ID == id {
				want.Credentials[i].Label = label
			}
		}
		// Inventory is ordered by label, so compare the renamed identity independently.
		if len(after.Credentials) != len(want.Credentials) {
			t.Fatal("credential count changed")
		}
		for _, expected := range want.Credentials {
			index := slices.IndexFunc(after.Credentials, func(key sshkeys.Key) bool { return key.ID == expected.ID })
			if index < 0 || !reflect.DeepEqual(after.Credentials[index], expected) {
				t.Fatalf("identity changed or missing: %+v", expected)
			}
		}
		if !reflect.DeepEqual(after.Machines, before.Machines) {
			t.Fatal("machines changed")
		}
		var stored []byte
		if err := s.writer.QueryRowContext(t.Context(), "SELECT private_key FROM fleet_credentials WHERE id=?", id).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(stored, material) {
			t.Fatal("encrypted material changed")
		}
		before = after
	}
	for _, refusal := range []struct {
		id, label string
		revision  uint64
		want      error
	}{
		{id, "Other", before.Revision, ErrFleetDuplicate},
		{"missing", "Other", before.Revision, ErrFleetNotFound},
		{id, "stale", before.Revision - 1, ErrStaleRevision},
		{id, "", before.Revision, sshkeys.ErrInvalidSettings},
	} {
		if _, err := s.RenameFleetCredential(t.Context(), refusal.revision, refusal.id, refusal.label); !errors.Is(err, refusal.want) {
			t.Fatalf("refusal %+v: %v", refusal, err)
		}
		after, err := s.FleetInventory(t.Context())
		if err != nil || !reflect.DeepEqual(after, before) {
			t.Fatalf("refusal changed inventory: %+v %v", after, err)
		}
	}
}

func TestRenameFleetCredentialPreservesAccess(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	snapshot, _, nodeID := fleetFixture(t, s)
	machineID := snapshot.Machines[0].ID
	created, err := s.CreateTopicLifecycle(t.Context(), Topic{ID: "rename", NodeID: nodeID, Name: "rename", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api"}, "op", ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	makeReady(t, s, created.TopicID, "op")
	snapshot, err = s.SetTopicFleetShare(t.Context(), snapshot.Revision, "rename", machineID, FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	fleetAccessFixture(t, s, "rename", machineID, nodeID)
	assertFleetAccess(t, s, "rename", machineID, 1, 1)
	after, err := s.RenameFleetCredential(t.Context(), snapshot.Revision, snapshot.Machines[0].CredentialID, "Renamed")
	if err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "rename", machineID, 1, 1)
	_, shares, err := s.TopicFleetShares(t.Context(), "rename")
	if err != nil || len(shares) != 1 || shares[0].Policy != FleetApproval {
		t.Fatalf("shares: %+v %v", shares, err)
	}
	if !reflect.DeepEqual(after.Machines, snapshot.Machines) {
		t.Fatal("machine references changed")
	}
}
