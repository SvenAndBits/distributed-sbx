package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestPreUpgradeRecreateCleanupRedeliveryKeepsAcceptedCustody(t *testing.T) {
	t.Parallel()

	const topic = "tpc_legacy_recreate"
	const before = `{"version":1,"current":{"operationId":"op_recreate","kind":"recreate","generation":2,"revision":3,"profileHash":"abc","daemon":"dmn_old","status":"accepted","resources":{"vms":["distributed-topic-tpc_legacy_recreate-g2"]},"cleanup":{"terminals":["trm_old"],"vms":["distributed-topic-tpc_legacy_recreate-g1"],"snapshots":["distributed-topic-tpc_legacy_recreate-g1"],"dockerWorking":["tpc_legacy_recreate-g1"]},"acceptedAt":"2026-08-24T12:00:00Z"}}`
	const redelivery = `{"operationId":"op_recreate","kind":"recreate","generation":2,"revision":3,"profileHash":"abc","daemon":"dmn_new","resources":{"vms":["distributed-topic-tpc_legacy_recreate-g2"]},"cleanup":{"terminals":["trm_old"],"vms":["distributed-topic-tpc_legacy_recreate-g1"],"snapshots":["distributed-topic-tpc_legacy_recreate-g1"],"dockerWorking":["tpc_legacy_recreate-g1"]}}`
	store := &AcceptanceStore{Dir: t.TempDir()}
	path := filepath.Join(store.Dir, topic+".json")
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	var accepted Acceptance
	if err := json.Unmarshal([]byte(redelivery), &accepted); err != nil {
		t.Fatal(err)
	}
	if err := store.Accept(topic, accepted); err != nil {
		t.Fatalf("redeliver old recreate: %v", err)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(onDisk, []byte(before)) {
		t.Fatalf("redelivery rewrote the acceptance: %s, %v", onDisk, err)
	}
}

func acceptanceStore(t *testing.T) *AcceptanceStore {
	t.Helper()
	return &AcceptanceStore{Dir: filepath.Join(t.TempDir(), "acceptance")}
}

func anAcceptance(opID string) Acceptance {
	return Acceptance{
		OperationID: opID, Kind: "prepare", Generation: 1, ProfileHash: "abc",
		Daemon: "d1", AcceptedAt: time.Date(2026, time.August, 24, 12, 0, 0, 0, time.UTC),
		Resources: protocol.TopicResources{VMs: []string{"tpc_1-g1"}, Snapshots: []string{"tpc_1-g1-disk"}},
	}
}

// The record moves accepted → running → replaced by last-applied, and every
// step survives a fresh store on the same directory — which is what a daemon
// restart is.
func TestAcceptanceLifecycleSurvivesRestart(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "acceptance")
	store := &AcceptanceStore{Dir: dir}

	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	record, found, err := (&AcceptanceStore{Dir: dir}).Read("tpc_1")
	if err != nil || !found {
		t.Fatalf("read after accept: found %v err %v", found, err)
	}
	if record.Current.Status != AcceptanceAccepted || record.Current.OperationID != "op_1" ||
		record.Current.Resources.VMs[0] != "tpc_1-g1" || record.LastApplied != nil {
		t.Fatalf("after accept: %+v", record)
	}

	if err := store.Run("tpc_1", "op_1"); err != nil {
		t.Fatalf("run: %v", err)
	}
	record, _, err = (&AcceptanceStore{Dir: dir}).Read("tpc_1")
	if err != nil || record.Current.Status != AcceptanceRunning {
		t.Fatalf("after run: %+v err %v", record, err)
	}

	applied := LastApplied{
		OperationID: "op_1", Generation: 1, Outcome: "succeeded", Digest: "sha256:abc",
		AppliedAt: time.Date(2026, time.August, 24, 12, 5, 0, 0, time.UTC),
	}
	if err := store.Complete("tpc_1", applied); err != nil {
		t.Fatalf("complete: %v", err)
	}
	record, found, err = (&AcceptanceStore{Dir: dir}).Read("tpc_1")
	if err != nil || !found {
		t.Fatalf("read after complete: found %v err %v", found, err)
	}
	if record.Current != nil || record.LastApplied == nil || *record.LastApplied != applied {
		t.Fatalf("after complete: %+v", record)
	}
}

func TestRecreateCleanupProofSurvivesRestartAndReconnect(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "acceptance")
	store := &AcceptanceStore{Dir: dir}
	accepted := anAcceptance("op_recreate")
	accepted.Kind = string(protocol.OperationRecreate)
	accepted.Generation = 2
	accepted.Cleanup = protocol.TopicResources{
		Terminals: []string{"ses_old"}, VMs: []string{"distributed-topic-tpc_1-g1"},
	}
	if err := store.Accept("tpc_1", accepted); err != nil {
		t.Fatalf("accept recreate: %v", err)
	}
	if err := store.Run("tpc_1", accepted.OperationID); err != nil {
		t.Fatalf("run recreate: %v", err)
	}
	proof := protocol.CleanupAck{
		TopicID: "tpc_1", OperationID: accepted.OperationID, Generation: 2,
		CompletedAt: time.Date(2026, time.August, 24, 12, 1, 0, 0, time.UTC),
		Terminals:   protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
		VMs:         protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
		Snapshots:   protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
		Prepared:    protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
		Output:      protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
		Signing:     protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
		Sentinels:   protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
		Minted:      protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
	}
	if err := store.RecordCleanup("tpc_1", accepted.OperationID, proof); err != nil {
		t.Fatalf("record cleanup: %v", err)
	}
	if err := store.Complete("tpc_1", LastApplied{
		OperationID: accepted.OperationID, Generation: 2, Outcome: string(protocol.OperationSucceeded), Cleanup: &proof,
	}); err != nil {
		t.Fatalf("complete recreate: %v", err)
	}

	restarted, err := New(Config{ID: "nod_1", Cols: 120, Rows: 40})
	if err != nil {
		t.Fatalf("restart node: %v", err)
	}
	restarted.UseLifecycleCustody(&AcceptanceStore{Dir: dir}, nil)
	inventory := restarted.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{
		TopicID: "tpc_1", Dir: t.TempDir(),
	}}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].Cleanup == nil ||
		inventory.Reports[0].Cleanup.OperationID != accepted.OperationID ||
		inventory.Reports[0].Cleanup.Terminals.Outcome != protocol.CleanupRemoved {
		t.Fatalf("reconnect cleanup proof = %+v", inventory.Reports)
	}
}

// Redelivery is idempotent and never rewinds: re-accepting the held
// operation keeps its running status, and a different command is refused
// while one is held.
func TestAcceptIsIdempotentAndRefusesASecondCommand(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Run("tpc_1", "op_1"); err != nil {
		t.Fatalf("run: %v", err)
	}

	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("re-accept: %v", err)
	}
	record, _, err := store.Read("tpc_1")
	if err != nil || record.Current.Status != AcceptanceRunning {
		t.Fatalf("re-accept rewound the record: %+v err %v", record, err)
	}

	if err := store.Accept("tpc_1", anAcceptance("op_2")); !errors.Is(err, ErrCommandHeld) {
		t.Fatalf("second command: err = %v", err)
	}
}

// A running record another daemon instance left behind is not held: that
// process is gone and nothing will ever complete its command. The next
// instance's command supersedes it instead of wedging behind it forever.
func TestARunningCommandOfADeadInstanceIsSuperseded(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Run("tpc_1", "op_1"); err != nil {
		t.Fatalf("run: %v", err)
	}

	reborn := anAcceptance("op_2")
	reborn.Daemon = "d2"
	if err := store.Accept("tpc_1", reborn); err != nil {
		t.Fatalf("the next instance's command: %v", err)
	}
	record, _, err := store.Read("tpc_1")
	if err != nil || record.Current.OperationID != "op_2" || record.Current.Daemon != "d2" ||
		record.Current.Status != AcceptanceAccepted {
		t.Fatalf("after the second instance: %+v err %v", record, err)
	}
}

// The next command replaces only the acceptance: the last-applied evidence of
// the finished one stays until its successor finishes.
func TestTheNextCommandKeepsThePriorEvidenceUntilItFinishes(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Complete("tpc_1", LastApplied{OperationID: "op_1", Generation: 1, Outcome: "succeeded"}); err != nil {
		t.Fatalf("complete: %v", err)
	}

	second := anAcceptance("op_2")
	second.Kind = "recreate"
	second.Generation = 2
	if err := store.Accept("tpc_1", second); err != nil {
		t.Fatalf("accept the second: %v", err)
	}
	record, _, err := store.Read("tpc_1")
	if err != nil || record.Current.OperationID != "op_2" ||
		record.LastApplied == nil || record.LastApplied.OperationID != "op_1" {
		t.Fatalf("mid-second: %+v err %v", record, err)
	}

	if err := store.Complete("tpc_1", LastApplied{OperationID: "op_2", Generation: 2, Outcome: "failed"}); err != nil {
		t.Fatalf("complete the second: %v", err)
	}
	record, _, err = store.Read("tpc_1")
	if err != nil || record.Current != nil || record.LastApplied.OperationID != "op_2" ||
		record.LastApplied.Outcome != "failed" {
		t.Fatalf("after the second: %+v err %v", record, err)
	}
}

// Run and Complete name the operation they are about, so a step of a command
// the topic does not hold is refused rather than applied to whatever is
// there.
func TestStepsOfAnUnheldOperationAreRefused(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	if err := store.Run("tpc_1", "op_1"); err == nil || !strings.Contains(err.Error(), "does not hold") {
		t.Fatalf("run with nothing held: %v", err)
	}
	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Run("tpc_1", "op_2"); err == nil || !strings.Contains(err.Error(), "does not hold") {
		t.Fatalf("run of another operation: %v", err)
	}
	if err := store.Complete("tpc_1", LastApplied{OperationID: "op_2", Outcome: "succeeded"}); err == nil ||
		!strings.Contains(err.Error(), "does not hold") {
		t.Fatalf("complete of another operation: %v", err)
	}
}

// A file this store cannot parse is an error on every path, never treated as
// an absence a new command may overwrite.
func TestACorruptRecordIsAnErrorNotAnAbsence(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	if err := os.MkdirAll(store.Dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "tpc_1.json"), []byte("{half"), 0o600); err != nil {
		t.Fatalf("corrupt: %v", err)
	}

	if _, _, err := store.Read("tpc_1"); err == nil {
		t.Fatalf("read parsed a corrupt record")
	}
	if err := store.Accept("tpc_1", anAcceptance("op_1")); err == nil {
		t.Fatalf("accept overwrote a corrupt record")
	}
}

func TestClearRemovesTheRecordAndClearingNothingSucceeds(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	if err := store.Clear("tpc_1"); err != nil {
		t.Fatalf("clear nothing: %v", err)
	}
	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Clear("tpc_1"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, found, err := store.Read("tpc_1"); err != nil || found {
		t.Fatalf("after clear: found %v err %v", found, err)
	}
	if err := store.Accept("tpc_2", Acceptance{OperationID: "op_1"}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Clear("../escape"); err == nil {
		t.Fatalf("a path escaped the directory")
	}
}

// Redelivery of an operation that already finished is answered from the
// last-applied evidence, never re-accepted: fresh custody for finished work
// would rewind a completed operation.
func TestRedeliveryOfAFinishedOperationIsNotReaccepted(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Complete("tpc_1", LastApplied{OperationID: "op_1", Generation: 1, Outcome: "succeeded"}); err != nil {
		t.Fatalf("complete: %v", err)
	}

	if err := store.Accept("tpc_1", anAcceptance("op_1")); err != nil {
		t.Fatalf("redelivery: %v", err)
	}
	record, _, err := store.Read("tpc_1")
	if err != nil || record.Current != nil || record.LastApplied.OperationID != "op_1" {
		t.Fatalf("redelivery rewound a finished operation: %+v err %v", record, err)
	}
}

// A running operation stays on the hub's delivery queue, so an activation that
// supersedes it races its redelivery. The revision fence is what settles that:
// the redelivered command is refused as stale rather than re-entered, even
// though the node is the one still running it.
func TestRedeliveryOfARunningOperationIsFencedByActivation(t *testing.T) {
	t.Parallel()

	store := acceptanceStore(t)
	suspend := anAcceptance("op_suspend")
	suspend.Kind, suspend.Revision = string(protocol.OperationSuspend), 4
	if err := store.Accept("tpc_1", suspend); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := store.Run("tpc_1", "op_suspend"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if err := store.FenceActivation("tpc_1", suspend.Generation, 5); err != nil {
		t.Fatalf("fence: %v", err)
	}
	if err := store.Accept("tpc_1", suspend); !errors.Is(err, ErrStaleCleanup) {
		t.Fatalf("redelivery behind an activation: %v", err)
	}
	record, _, err := store.Read("tpc_1")
	if err != nil || record.Current == nil || record.Current.Status != AcceptanceRunning {
		t.Fatalf("the refused redelivery disturbed the running record: %+v err %v", record, err)
	}
}
