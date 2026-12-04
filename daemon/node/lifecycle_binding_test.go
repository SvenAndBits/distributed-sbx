package node_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// lifecycleSink collects announced progress reports.
type lifecycleSink struct {
	mu       sync.Mutex
	reports  []protocol.LifecycleProgressReport
	terminal chan protocol.LifecycleProgressReport
}

type injectedLifecycleStore struct {
	*node.AcceptanceStore
	runErr            error
	completeErr       error
	runAttempted      chan struct{}
	runPersisted      chan struct{}
	releaseRun        chan struct{}
	completeAttempted chan struct{}
}

func (s *injectedLifecycleStore) Run(topicID, operationID string) error {
	if s.runAttempted != nil {
		s.runAttempted <- struct{}{}
	}
	if s.runErr != nil {
		return s.runErr
	}
	if err := s.AcceptanceStore.Run(topicID, operationID); err != nil {
		return err
	}
	if s.runPersisted != nil {
		s.runPersisted <- struct{}{}
	}
	if s.releaseRun != nil {
		<-s.releaseRun
	}
	return nil
}

func (s *injectedLifecycleStore) Complete(topicID string, applied node.LastApplied) error {
	if s.completeAttempted != nil {
		s.completeAttempted <- struct{}{}
	}
	if s.completeErr != nil {
		return s.completeErr
	}
	return s.AcceptanceStore.Complete(topicID, applied)
}

func (s *lifecycleSink) announce(report protocol.LifecycleProgressReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reports = append(s.reports, report)
	if report.Status == protocol.OperationSucceeded || report.Status == protocol.OperationFailed {
		if s.terminal == nil {
			s.terminal = make(chan protocol.LifecycleProgressReport, 1)
		}
		s.terminal <- report
	}
}

func (s *lifecycleSink) all() []protocol.LifecycleProgressReport {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]protocol.LifecycleProgressReport{}, s.reports...)
}

func boundNode(t *testing.T) (*node.Node, *node.AcceptanceStore, *lifecycleSink, string) {
	t.Helper()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	preparedMarks(t, n)
	sandboxStores(t, n)

	return n, store, sink, sandboxedCheckout(t)
}

func awaitTerminalLifecycleReport(t *testing.T, sink *lifecycleSink) protocol.LifecycleProgressReport {
	t.Helper()

	sink.mu.Lock()
	if sink.terminal == nil {
		sink.terminal = make(chan protocol.LifecycleProgressReport, 1)
	}
	terminal := sink.terminal
	sink.mu.Unlock()
	select {
	case report := <-terminal:
		return report
	// Completion includes real Git, native credential SQLite reads and durable
	// custody writes. Use the sandbox I/O budget, not a five-second timing assertion.
	case <-time.After(callBudget):
		t.Fatalf("lifecycle did not finish: %+v", sink.all())
		return protocol.LifecycleProgressReport{}
	}
}

// The preparation's diagnostics land in the topic's operation-output file
// under the held operation's id — what the hub's stream URL names — and the
// file is finished with the preparation and gone with the topic.
func TestPreparationWritesItsOutputUnderTheHeldOperation(t *testing.T) {
	t.Parallel()

	n, _, _, checkout := boundNode(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_out", OperationID: "opn_out", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_out", "ready")

	// The file is finished when the preparing goroutine returns, which is
	// after the topic went ready — so the finish is awaited, not assumed.
	store := n.OperationOutput()
	var view oplog.View
	deadline := time.Now().Add(10 * time.Second)
	for {
		var err error
		view, err = store.Read(protocol.TopicResourceIdentity("tpc_out", 1), "opn_out")
		if err != nil {
			t.Fatalf("read the operation output: %v", err)
		}
		if view.Finished || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !view.Finished {
		t.Fatal("the preparation ended but its output file is not finished")
	}
	// The recording sandbox's Prepare reports one clone chunk; it is the
	// file's one committed line.
	if len(view.Events) != 1 || view.Events[0].Line != "Cloning into 'widgets'..." || view.Events[0].Kind != protocol.OutputLine {
		t.Fatalf("output = %+v, want the clone line alone", view.Events)
	}
	if _, err := store.Read(protocol.TopicResourceIdentity("tpc_out", 1), "opn_other"); !errors.Is(err, oplog.ErrReplaced) {
		t.Fatalf("another operation's read: %v, want ErrReplaced", err)
	}

	identity := protocol.TopicResourceIdentity("tpc_out", 1)
	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: "tpc_out", OperationID: "clup_out", Generation: 1,
		Resources: protocol.TopicResources{Output: []string{identity}},
	})
	if err != nil {
		t.Fatalf("cleanup output: %v", err)
	}
	if ack.Output.Outcome != protocol.CleanupRemoved {
		t.Fatalf("cleanup output = %+v, want removed", ack.Output)
	}
	if _, err := store.Read(identity, "opn_out"); !errors.Is(err, oplog.ErrNoOutput) {
		t.Fatalf("after cleanup: %v, want ErrNoOutput", err)
	}
}

// The accepted preparation reports its phases and ending against the
// operation the hub delivered, and custody finishes with last-applied
// evidence.
func TestPreparationReportsAgainstTheHeldCommand(t *testing.T) {
	t.Parallel()

	n, store, sink, checkout := boundNode(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_bound", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_bound", "ready")

	deadline := time.Now().Add(5 * time.Second)
	var reports []protocol.LifecycleProgressReport
	for {
		reports = sink.all()
		if len(reports) >= 2 && reports[len(reports)-1].Status == protocol.OperationSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reports never reached success: %+v", reports)
		}
		time.Sleep(5 * time.Millisecond)
	}

	var lastSeq uint64
	// Every Sandbox preparation records what booted: the success report
	// carries the digest the runtime answered for the image, and nothing
	// before it does.
	if last := reports[len(reports)-1]; last.Digest != fakeDigest(testDefaultImage) {
		t.Fatalf("the success report carries digest %q, want the runtime's answer for the default image", last.Digest)
	}
	for _, report := range reports[:len(reports)-1] {
		if report.Digest != "" {
			t.Fatalf("a progress report carries a digest: %+v", report)
		}
	}
	for i, report := range reports {
		if report.TopicID != "tpc_bound" || report.OperationID != "opn_1" ||
			report.Generation != 1 || report.Daemon == "" {
			t.Fatalf("report %d misnames its work: %+v", i, report)
		}
		if report.Seq <= lastSeq {
			t.Fatalf("report %d does not advance the sequence: %+v", i, reports)
		}
		lastSeq = report.Seq
		if i < len(reports)-1 {
			if report.Status != protocol.OperationRunning || report.Phase == "" {
				t.Fatalf("report %d is not phased progress: %+v", i, report)
			}
		}
	}

	record, _, err := store.Read("tpc_bound")
	if err != nil || record.Current != nil || record.LastApplied == nil {
		t.Fatalf("custody = %+v err %v", record, err)
	}
	if record.LastApplied.OperationID != "opn_1" || record.LastApplied.Outcome != "succeeded" {
		t.Fatalf("last applied = %+v", record.LastApplied)
	}
}

func TestTerminalReportsWaitForDurableCompletion(t *testing.T) {
	for _, test := range []struct {
		name       string
		prepareErr error
	}{
		{name: "success"},
		{name: "failure", prepareErr: errors.New("the VM would not boot")},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newRecordingSandbox()
			fake.prepareErr = test.prepareErr
			n := nodeWith(t, node.Config{})
			n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			dir := filepath.Join(t.TempDir(), "lifecycle")
			store := &injectedLifecycleStore{
				AcceptanceStore:   &node.AcceptanceStore{Dir: dir},
				completeErr:       errors.New("injected completion persistence failure"),
				completeAttempted: make(chan struct{}, 1),
			}
			sink := &lifecycleSink{}
			n.UseLifecycleCustody(store, sink.announce)
			checkout := sandboxedCheckout(t)
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
				TopicID: "tpc_complete", OperationID: "opn_complete", Kind: protocol.OperationPrepare,
				Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
				EffectiveSandboxConfig: testSandboxStamp(t, checkout),
			}); err != nil {
				t.Fatalf("accept: %v", err)
			}
			<-store.completeAttempted
			if err := n.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			record, _, err := (&node.AcceptanceStore{Dir: dir}).Read("tpc_complete")
			if err != nil || record.Current == nil || record.Current.Status != node.AcceptanceRunning || record.LastApplied != nil {
				t.Fatalf("recoverable custody = %+v, error %v", record, err)
			}
			for _, report := range sink.all() {
				if report.Status == protocol.OperationSucceeded || report.Status == protocol.OperationFailed {
					t.Fatalf("terminal report escaped failed completion: %+v", report)
				}
			}
		})
	}
}

// The durable phase is the finest one in hand: a setup command's own words
// reach the hub, not just the dialog's four coarse steps — and one fine phase
// costs one report however many output chunks arrive under it.
func TestDurablePhasesAreTheFineOnes(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.progress = []vm.Progress{
		{Phase: vm.PhaseCloning, Output: "Cloning into 'widgets'...\n"},
		{Phase: "setup 1/2: npm install", Output: "added 1 package\n"},
		{Phase: "setup 1/2: npm install", Output: "audited 1 package\n"},
	}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	checkout := sandboxedCheckout(t)

	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_fine", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_fine", "ready")

	deadline := time.Now().Add(5 * time.Second)
	var reports []protocol.LifecycleProgressReport
	for {
		reports = sink.all()
		if len(reports) > 0 && reports[len(reports)-1].Status == protocol.OperationSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reports never reached success: %+v", reports)
		}
		time.Sleep(5 * time.Millisecond)
	}

	var phases []string
	for _, report := range reports[:len(reports)-1] {
		phases = append(phases, report.Phase)
	}
	// The setup command appears in its own words, exactly once — the second
	// output chunk under it changed nothing durable.
	fine := 0
	for _, phase := range phases {
		if phase == "setup 1/2: npm install" {
			fine++
		}
		if phase == "running setup" {
			t.Fatalf("a coarse fold reached the hub: %v", phases)
		}
	}
	if fine != 1 {
		t.Fatalf("the fine setup phase was reported %d times, want once: %v", fine, phases)
	}
}

// The reset path binds too: a hard reset started right after the hub
// delivered a recreate command reports its phases and its ending against
// that operation — the cross-process seam the hub's custody-before-reset
// ordering exists for.
func TestAHardResetReportsAgainstFreshCustody(t *testing.T) {
	t.Parallel()

	n, store, sink, checkout := boundNode(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_reset", OperationID: "opn_re", Kind: protocol.OperationRecreate,
		Generation: 2, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		Cleanup:                hardResetCommand(t, "tpc_reset", checkout).Cleanup,
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if report := awaitTerminalLifecycleReport(t, sink); report.Status != protocol.OperationSucceeded {
		t.Fatalf("the reset did not succeed: %+v", report)
	}
	if preparation, found := n.TopicPreparation("tpc_reset"); !found || preparation.Status != "ready" {
		t.Fatalf("reset preparation = %+v, found %v", preparation, found)
	}
	reports := sink.all()
	for i, report := range reports {
		if report.OperationID != "opn_re" || report.Generation != 2 {
			t.Fatalf("report %d is not against the delivered custody: %+v", i, report)
		}
	}

	record, _, err := store.Read("tpc_reset")
	if err != nil || record.Current != nil || record.LastApplied == nil ||
		record.LastApplied.OperationID != "opn_re" || record.LastApplied.Outcome != "succeeded" {
		t.Fatalf("custody = %+v err %v", record, err)
	}
}

func TestLegacyGenerationHardRecreateCleansZeroBeforeCreatingOne(t *testing.T) {
	t.Parallel()

	const topic = "tpc_legacy_recreate"
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatalf("sentinel store: %v", err)
	}
	minted := mintStoreAt(t, stateDir)
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, "{}"), minted)
	prepared := preparedMarks(t, n)
	output := &oplog.Store{Dir: filepath.Join(t.TempDir(), "output")}
	n.UseOperationOutput(output)
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)

	legacy := protocol.TopicResourceIdentity(topic, 0)
	if _, err := prepared.Mark(legacy, 0, []string{}, []string{}); err != nil {
		t.Fatalf("mark legacy preparation: %v", err)
	}
	writer, err := output.Start(legacy, "op_legacy")
	if err != nil {
		t.Fatalf("start legacy output: %v", err)
	}
	if err := writer.Finish(); err != nil {
		t.Fatalf("finish legacy output: %v", err)
	}
	if _, err := sentinels.For(legacy, "anthropic", sandbox.TokenShapeOpaque, oauthgrant.Grant{}); err != nil {
		t.Fatalf("seed legacy sentinels: %v", err)
	}
	if _, err := minted.Mint(legacy, "anthropic", "legacy-secret", nil); err != nil {
		t.Fatalf("seed legacy minted secret: %v", err)
	}
	fake.inventory = []vm.TopicResources{{
		Topic: topic, Generation: 0,
		Sandbox: protocol.SandboxResourceIdentity(topic, 0), Snapshot: protocol.SandboxResourceIdentity(topic, 0),
	}}
	deletedBeforeCreate := make(chan bool, 1)
	fake.onDelete = func(string) { deletedBeforeCreate <- !fake.isReady(topic, 1) }

	command := legacyHardResetCommand(t, topic, sandboxedCheckout(t))
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "op_legacy_recreate", Kind: protocol.OperationRecreate,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: command.Dir, ProfileHash: "legacy-profile",
		Cleanup:                command.Cleanup,
		EffectiveSandboxConfig: command.EffectiveSandboxConfig,
	}); err != nil {
		t.Fatalf("accept legacy recreate: %v", err)
	}
	report := awaitTerminalLifecycleReport(t, sink)
	if report.Status != protocol.OperationSucceeded || report.Cleanup == nil {
		t.Fatalf("legacy recreate report = %+v, failure = %+v", report, report.Failure)
	}
	for category, result := range map[string]protocol.CleanupResult{
		"vms": report.Cleanup.VMs, "snapshots": report.Cleanup.Snapshots,
		"prepared": report.Cleanup.Prepared, "output": report.Cleanup.Output,
		"sentinels": report.Cleanup.Sentinels,
		"minted":    report.Cleanup.Minted,
	} {
		if result.Outcome != protocol.CleanupRemoved {
			t.Errorf("legacy %s cleanup = %+v, want removed", category, result)
		}
	}
	if before := <-deletedBeforeCreate; !before {
		t.Fatal("generation one was created before legacy generation zero was deleted")
	}
	if report.Cleanup.Signing.Outcome != protocol.CleanupAbsent {
		t.Fatal("legacy cleanup invented SSH helper custody")
	}
	deleteCall := <-fake.deleteCalls
	if deleteCall.Topic != topic || deleteCall.Generation != 0 {
		t.Fatalf("legacy delete = %+v", deleteCall)
	}
	if !fake.isReady(topic, 1) || fake.isReady(topic, 0) {
		t.Fatalf("ready generations after recreate: zero=%v one=%v", fake.isReady(topic, 0), fake.isReady(topic, 1))
	}
	if _, present, err := prepared.Read(legacy); err != nil || present {
		t.Fatalf("legacy prepared state: present %v, err %v", present, err)
	}
	if present, err := output.Present(legacy); err != nil || present {
		t.Fatalf("legacy output: present %v, err %v", present, err)
	}
	if held, err := sentinels.Held(legacy); err != nil || len(held) != 0 {
		t.Fatalf("legacy sentinels = %v, err %v", held, err)
	}
	if held, err := minted.Held(legacy); err != nil || held {
		t.Fatalf("legacy minted custody = %v, err %v", held, err)
	}
	record, _, err := store.Read(topic)
	if err != nil || record.LastApplied == nil || record.LastApplied.Cleanup == nil ||
		record.LastApplied.Cleanup.Generation != 1 {
		t.Fatalf("persisted legacy cleanup proof = %+v, err %v", record, err)
	}
}

func TestResetPersistsRunningCustodyBeforeSideEffects(t *testing.T) {
	const topic = "tpc_ordered_reset"
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)
	checkout := sandboxedCheckout(t)
	initialStore := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "initial-lifecycle")}
	n.UseLifecycleCustody(initialStore, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_prepare", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, n, topic, "ready")
	awaitCustodySettled(t, initialStore, topic)
	drainPreparation(t, fake)
	fake.inventory = []vm.TopicResources{{
		Topic: topic, Generation: 1, Sandbox: protocol.SandboxResourceIdentity(topic, 1),
	}}

	store := &injectedLifecycleStore{
		AcceptanceStore: &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "reset-lifecycle")},
		runPersisted:    make(chan struct{}, 1),
		releaseRun:      make(chan struct{}),
	}
	managerCustody := make(chan string, 1)
	fake.onDelete = func(string) {
		record, _, err := store.Read(topic)
		if err != nil || record.Current == nil {
			managerCustody <- ""
			return
		}
		managerCustody <- record.Current.Status
	}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	accepted := make(chan error, 1)
	go func() {
		accepted <- n.AcceptLifecycleCommand(protocol.LifecycleCommand{
			TopicID: topic, OperationID: "opn_recreate", Kind: protocol.OperationRecreate,
			Generation: 2, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
			Cleanup:                hardResetCommand(t, topic, checkout).Cleanup,
			EffectiveSandboxConfig: testSandboxStamp(t, checkout),
		})
	}()
	<-store.runPersisted

	record, _, err := store.Read(topic)
	if err != nil || record.Current == nil || record.Current.Status != node.AcceptanceRunning {
		t.Fatalf("custody before reset side effects = %+v, error %v", record, err)
	}
	if preparation, found := n.TopicPreparation(topic); !found || preparation.Status != "ready" || !fake.isReady(topic, 1) {
		t.Fatalf("environment changed before running persisted: preparation %+v, found %v, runtime ready %v",
			preparation, found, fake.isReady(topic, 1))
	}
	select {
	case deleted := <-fake.deletes:
		t.Fatalf("manager deleted %s before running custody was released", deleted)
	default:
	}
	close(store.releaseRun)
	if err := <-accepted; err != nil {
		t.Fatalf("accept recreate: %v", err)
	}
	report := awaitTerminalLifecycleReport(t, sink)
	if report.Status != protocol.OperationSucceeded {
		t.Fatalf("recreate report = %+v", report)
	}
	if report.Cleanup == nil {
		t.Fatal("recreate success carried no cleanup proof")
	}
	for category, result := range map[string]protocol.CleanupResult{
		"terminals": report.Cleanup.Terminals, "vms": report.Cleanup.VMs,
		"snapshots": report.Cleanup.Snapshots, "prepared": report.Cleanup.Prepared,
		"output": report.Cleanup.Output, "signing": report.Cleanup.Signing,
		"sentinels": report.Cleanup.Sentinels, "minted": report.Cleanup.Minted,
	} {
		if result.Outcome != protocol.CleanupRemoved && result.Outcome != protocol.CleanupAbsent {
			t.Errorf("%s cleanup = %+v, want a terminal success", category, result)
		}
	}
	if status := <-managerCustody; status != node.AcceptanceRunning {
		t.Fatalf("manager's first side effect saw custody %q, want running", status)
	}
}

func TestResetRunFailureLeavesTheEnvironmentUntouched(t *testing.T) {
	const topic = "tpc_run_failure"
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	checkout := sandboxedCheckout(t)
	initialStore := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "initial-lifecycle")}
	n.UseLifecycleCustody(initialStore, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_prepare", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, n, topic, "ready")
	awaitCustodySettled(t, initialStore, topic)
	drainPreparation(t, fake)

	store := &injectedLifecycleStore{
		AcceptanceStore: &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "reset-lifecycle")},
		runErr:          errors.New("injected running persistence failure"),
		runAttempted:    make(chan struct{}, 1),
	}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_restart", Kind: protocol.OperationRestart,
		Generation: 2, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err == nil || !strings.Contains(err.Error(), "injected running persistence failure") {
		t.Fatalf("accept restart error = %v, want running persistence failure", err)
	}
	<-store.runAttempted

	record, _, err := store.Read(topic)
	if err != nil || record.Current == nil || record.Current.Status != node.AcceptanceAccepted || record.LastApplied != nil {
		t.Fatalf("custody after failed Run = %+v, error %v", record, err)
	}
	if preparation, found := n.TopicPreparation(topic); !found || preparation.Status != "ready" || !fake.isReady(topic, 1) {
		t.Fatalf("failed Run changed the environment: preparation %+v, found %v, runtime ready %v",
			preparation, found, fake.isReady(topic, 1))
	}
	select {
	case deleted := <-fake.deletes:
		t.Fatalf("failed Run reached manager delete for %s", deleted)
	default:
	}
	select {
	case reset := <-fake.softResets:
		t.Fatalf("failed Run reached manager reset for %s", reset)
	default:
	}
	for _, report := range sink.all() {
		if report.Status == protocol.OperationSucceeded || report.Status == protocol.OperationFailed {
			t.Fatalf("failed Run announced terminal reset: %+v", report)
		}
	}
}

func TestAFailedRestartReportsOnlyTheEnvironmentItRetained(t *testing.T) {
	for _, test := range []struct {
		name       string
		arrange    func(t *testing.T, fake *recordingSandbox, checkout string)
		wantState  string
		wantRetain protocol.LifecycleState
	}{
		{
			name: "pre-stop failure keeps ready",
			arrange: func(t *testing.T, _ *recordingSandbox, checkout string) {
				t.Helper()
				runGit(t, checkout, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
			},
			wantState: "ready", wantRetain: protocol.LifecycleReady,
		},
		{
			name: "valid snapshot without a VM keeps stopped",
			arrange: func(_ *testing.T, fake *recordingSandbox, _ string) {
				fake.softErr = errors.New("the replacement VM would not boot")
				fake.softFailureState = vm.StateArchived
			},
			wantState: "archived", wantRetain: protocol.LifecycleStopped,
		},
		{
			name: "missing evidence becomes failed",
			arrange: func(_ *testing.T, fake *recordingSandbox, _ string) {
				fake.softErr = errors.New("the replacement VM disappeared")
				fake.softFailureState = vm.StateAbsent
			},
			wantState: "failed",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			const topic = "tpc_restart_failure"
			fake := newRecordingSandbox()
			n := nodeWith(t, node.Config{})
			n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			marks := preparedMarks(t, n)
			checkout, _ := gitSandboxCheckout(t, "# valid config\n")
			prepareSandboxLifecycle(t, n, topic, checkout)
			awaitCall(t, fake.prepared)
			awaitPrep(t, n, topic, "ready")
			drainPreparation(t, fake)

			store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
			sink := &lifecycleSink{}
			n.UseLifecycleCustody(store, sink.announce)
			test.arrange(t, fake, checkout)
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
				TopicID: topic, OperationID: "opn_restart", Kind: protocol.OperationRestart,
				Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
				EffectiveSandboxConfig: testSandboxStamp(t, checkout),
			}); err != nil {
				t.Fatalf("accept restart: %v", err)
			}

			report := awaitTerminalLifecycleReport(t, sink)
			if report.Status != protocol.OperationFailed || report.Retained != test.wantRetain {
				t.Fatalf("failed report = %+v, want retained %q", report, test.wantRetain)
			}
			if preparation, found := n.TopicPreparation(topic); !found || preparation.Status != test.wantState {
				t.Fatalf("restart preparation = %+v, found %v, want %s", preparation, found, test.wantState)
			}
			record, _, err := store.Read(topic)
			if err != nil || record.LastApplied == nil || record.LastApplied.Retained != string(test.wantRetain) {
				t.Fatalf("last-applied evidence = %+v, %v", record.LastApplied, err)
			}
			if marked, err := marks.Prepared(protocol.TopicResourceIdentity(topic, 1)); err != nil || !marked {
				t.Fatalf("restart discarded the prepared-disk mark: marked %v, error %v", marked, err)
			}
		})
	}
}

// readyForRestart is a sandboxed topic already prepared on a node, with fresh
// lifecycle custody and an operation-output store wired for the restart that
// follows. It is the arrangement a restart actually meets: an environment on
// disk, and a hub about to command it.
func readyForRestart(t *testing.T, topic string, arrange func(*recordingSandbox, string)) (
	*node.Node, *node.AcceptanceStore, *lifecycleSink, string,
) {
	t.Helper()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	checkout, _ := gitSandboxCheckout(t, "# valid config\n")
	prepareSandboxLifecycle(t, n, topic, checkout)
	awaitCall(t, fake.prepared)
	awaitPrep(t, n, topic, "ready")
	drainPreparation(t, fake)

	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})
	if arrange != nil {
		arrange(fake, checkout)
	}

	return n, store, sink, checkout
}

// awaitFinishedOutput reads an operation's output file once its producer has
// closed it. The writer is finished on the goroutine that ran the operation,
// after the terminal report, so the wait is on the file rather than on the
// report that preceded it.
func awaitFinishedOutput(t *testing.T, n *node.Node, topic string, generation uint64, operationID string) oplog.View {
	t.Helper()

	store := n.OperationOutput()
	deadline := time.Now().Add(10 * time.Second)
	for {
		view, err := store.Read(protocol.TopicResourceIdentity(topic, generation), operationID)
		if err != nil {
			t.Fatalf("read the operation output: %v", err)
		}
		if view.Finished {
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("the operation output file never finished: %+v", view.Events)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func outputLines(view oplog.View) []string {
	lines := []string{}
	for _, event := range view.Events {
		lines = append(lines, event.Line)
	}

	return lines
}

// A restart is an operation like any other: its phases reach the hub, and the
// same phases reach the per-operation output file the dialog's tail renders.
// Before this the restart wrote nothing at all — a snapshot boot produces no
// guest output, so an empty file was the whole account of the work.
func TestARestartReportsItsPhasesAndWritesThem(t *testing.T) {
	t.Parallel()

	const topic = "tpc_restart_output"
	n, _, sink, checkout := readyForRestart(t, topic, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_restart", Kind: protocol.OperationRestart,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept restart: %v", err)
	}
	if report := awaitTerminalLifecycleReport(t, sink); report.Status != protocol.OperationSucceeded {
		t.Fatalf("restart report = %+v, want succeeded", report)
	}

	// The restart's own steps and the VM package's three, in the order the
	// work happens — the same list the dialog draws.
	want := []string{
		"updating the checkout", "reading the configuration", "restarting the VM",
		vm.PhaseStopping, vm.PhaseSnapshotting, vm.PhaseBooting,
	}
	lines := outputLines(awaitFinishedOutput(t, n, topic, 1, "opn_restart"))
	if !slices.Equal(lines, want) {
		t.Fatalf("output lines = %v, want %v", lines, want)
	}

	var phases []string
	for _, report := range sink.all() {
		if report.Status == protocol.OperationRunning {
			phases = append(phases, report.Phase)
		}
	}
	if !slices.Equal(phases, want) {
		t.Fatalf("reported phases = %v, want %v", phases, want)
	}
}

// The failure an operator hit on real hardware — a fetch that could not reach
// the origin — must be readable in both places the dialog looks: the durable
// failure record, and the tail of the operation's output.
func TestAFailedRestartPutsItsCauseInTheRecordAndTheTail(t *testing.T) {
	t.Parallel()

	const topic = "tpc_restart_cause"
	n, store, sink, checkout := readyForRestart(t, topic, func(_ *recordingSandbox, checkout string) {
		// An origin that is not there: the fetch fails, and the contract says a
		// restart that could not even ask upstream does not proceed.
		runGit(t, checkout, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	})
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_restart", Kind: protocol.OperationRestart,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept restart: %v", err)
	}

	report := awaitTerminalLifecycleReport(t, sink)
	if report.Status != protocol.OperationFailed || report.Failure == nil {
		t.Fatalf("restart report = %+v, want a failure", report)
	}
	if !strings.Contains(report.Failure.Message, "could not fetch the host clone") {
		t.Fatalf("failure message = %q, want the fetch's own words", report.Failure.Message)
	}
	if report.Failure.Phase != "updating the checkout" {
		t.Fatalf("failure phase = %q, want the step it died at", report.Failure.Phase)
	}
	record, _, err := store.Read(topic)
	if err != nil || record.LastApplied == nil ||
		record.LastApplied.Outcome != string(protocol.OperationFailed) {
		t.Fatalf("last-applied evidence = %+v, %v", record.LastApplied, err)
	}

	// git's own words span several lines, so the tail is read whole: the step
	// the work died at first, then the cause under it.
	lines := outputLines(awaitFinishedOutput(t, n, topic, 1, "opn_restart"))
	if len(lines) == 0 || lines[0] != "updating the checkout" {
		t.Fatalf("output lines = %v, want the failing step first", lines)
	}
	if !strings.Contains(strings.Join(lines[1:], "\n"), "could not fetch the host clone") {
		t.Fatalf("output lines = %v, want the cause under the step", lines)
	}
}

// A command the node turns down before any work starts still has to reach the
// operator: the dialog reads the tail, and a refusal that is only in the
// durable record leaves that pane empty at the moment it is being read. The
// output file is opened for the one line, under the operation the hub named.
// Every topic runs in a sandbox: a node without a sandbox manager refuses
// every lifecycle command at acceptance and holds no custody for it.
func TestANodeWithoutSandboxSupportRefusesEveryCommand(t *testing.T) {
	t.Parallel()

	n := nodeWith(t, node.Config{})
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	n.UseLifecycleCustody(store, (&lifecycleSink{}).announce)
	checkout := sandboxedCheckout(t)
	for _, kind := range []protocol.OperationKind{
		protocol.OperationPrepare, protocol.OperationRestart, protocol.OperationRecreate,
		protocol.OperationSuspend, protocol.OperationActivate, protocol.OperationRearmRelay,
	} {
		err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
			TopicID: "tpc_incapable", OperationID: "opn_" + string(kind), Kind: kind,
			Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets",
			Dir: checkout, ProfileHash: "abc", EffectiveSandboxConfig: testSandboxStamp(t, checkout),
		})
		if !errors.Is(err, node.ErrInvalid) || !strings.Contains(err.Error(), "cannot run sandboxes") {
			t.Fatalf("%s on a node without sandbox support = %v, want a refusal", kind, err)
		}
	}
	if _, held, err := store.Read("tpc_incapable"); err != nil || held {
		t.Fatalf("refused commands left custody: held %v, err %v", held, err)
	}
}

func TestARefusedCommandWritesItsCauseToTheTail(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		kind protocol.OperationKind
		want string
	}{
		{
			name: "an operation the node does not know",
			kind: protocol.OperationKind("teleport"),
			want: `unknown lifecycle operation "teleport"`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			n := nodeWith(t, node.Config{})
			n.UseSandbox(newRecordingSandbox(), catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
			sink := &lifecycleSink{}
			n.UseLifecycleCustody(store, sink.announce)
			n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})

			checkout := sandboxedCheckout(t)
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
				TopicID: "tpc_refused", OperationID: "opn_refused", Kind: test.kind,
				Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets",
				Dir: checkout, ProfileHash: "abc", EffectiveSandboxConfig: testSandboxStamp(t, checkout),
			}); err != nil {
				t.Fatalf("accept: %v", err)
			}

			report := awaitTerminalLifecycleReport(t, sink)
			if report.Status != protocol.OperationFailed || report.Failure == nil ||
				!strings.Contains(report.Failure.Message, test.want) {
				t.Fatalf("refusal report = %+v, want a failure saying %q", report.Failure, test.want)
			}

			// Under the hub's own operation id, so the stream the dialog opens
			// can address it — an empty id would be unreachable by any request.
			lines := outputLines(awaitFinishedOutput(t, n, "tpc_refused", 1, "opn_refused"))
			if !strings.Contains(strings.Join(lines, "\n"), test.want) {
				t.Fatalf("output lines = %v, want the refusal among them", lines)
			}
		})
	}
}

// A failing preparation completes custody with the failure and reports it,
// message included, against the held operation.
func TestAFailedPreparationReportsItsFailure(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.prepareErr = errors.New("the VM would not boot")
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})

	checkout := sandboxedCheckout(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_bad", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_bad", "failed")

	deadline := time.Now().Add(5 * time.Second)
	for {
		reports := sink.all()
		if len(reports) > 0 && reports[len(reports)-1].Status == protocol.OperationFailed {
			last := reports[len(reports)-1]
			failure := last.Failure
			if failure == nil || failure.Code != "preparation_failed" ||
				failure.Message == "" || failure.Generation != 1 {
				t.Fatalf("failure = %+v", failure)
			}
			// The report says where the work died — the fake's one reported
			// phase — on the report and inside the failure alike, so the
			// dialog can place the failed step.
			if last.Phase != "cloning" || failure.Phase != "cloning" {
				t.Fatalf("failed report phase = %q / %q, want the phase the preparation died at",
					last.Phase, failure.Phase)
			}

			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no failed report arrived: %+v", reports)
		}
		time.Sleep(5 * time.Millisecond)
	}

	record, _, err := store.Read("tpc_bad")
	if err != nil || record.Current != nil ||
		record.LastApplied == nil || record.LastApplied.Outcome != "failed" {
		t.Fatalf("custody = %+v err %v", record, err)
	}

	// The cause is in the operation's output too, under what the phase wrote.
	// The record is what the dialog reads and the tail is what it renders, and
	// a failure the tail does not carry is a pane that goes blank at the one
	// moment it is being read.
	lines := outputLines(awaitFinishedOutput(t, n, "tpc_bad", 1, "opn_1"))
	if !slices.Contains(lines, "the VM would not boot") {
		t.Fatalf("output lines = %v, want the failure's cause among them", lines)
	}
}

// The pull is most of a first topic's wait, and it is reported as the step it
// is: an image the runtime does not hold is announced, naming the image, before
// the create that pulls it — so the dialog's first step is the pull and not a
// boot that seems to hang.
func TestAPreparationReportsThePullAsTheImageStep(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.imageAbsent = true
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})

	checkout := sandboxedCheckout(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_pull", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_pull", "ready")

	var phases []string
	for _, report := range sink.all() {
		phases = append(phases, report.Phase)
	}
	// Named for the image, and before the fake's own first phase: the dialog
	// folds it onto its image step (`coarseOf`, `operation-progress.tsx`).
	pull := slices.Index(phases, "pulling "+testDefaultImage)
	if pull < 0 {
		t.Fatalf("phases %q, want the pull among them", phases)
	}
	if clone := slices.Index(phases, "cloning"); clone >= 0 && clone < pull {
		t.Fatalf("phases %q, want the pull reported before the clone", phases)
	}
}

// The inventory answers from custody and the machine together: a finished
// operation carries its evidence, asking again advances this daemon's
// snapshot sequence, and a command a dead daemon left running is process_lost.
// awaitCustodySettled waits until the topic's held command has completed —
// ready in the prep map and settled custody are two writes, and only the
// second makes the inventory's answer terminal.
func awaitCustodySettled(t *testing.T, store *node.AcceptanceStore, topicID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		record, found, err := store.Read(topicID)
		if err != nil {
			t.Fatalf("read custody: %v", err)
		}
		if found && record.Current == nil && record.LastApplied != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("custody never settled: %+v", record)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLifecycleInventoryAnswersFromCustodyAndTheMachine(t *testing.T) {
	t.Parallel()

	n, custody, _, checkout := boundNode(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_done", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_done", "ready")
	awaitCustodySettled(t, custody, "tpc_done")

	query := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{
		{TopicID: "tpc_done"},
		{TopicID: "tpc_nothing"},
	}}
	inventory := n.LifecycleInventory(t.Context(), query)
	if len(inventory.Reports) != 2 {
		t.Fatalf("reports = %+v", inventory.Reports)
	}
	done := inventory.Reports[0]
	if done.TopicID != "tpc_done" || done.OperationID != "opn_1" ||
		done.Outcome != protocol.OperationSucceeded ||
		done.Evidence != protocol.LifecycleEvidenceReady || done.Seq != 1 || done.Daemon == "" {
		t.Fatalf("finished topic = %+v", done)
	}
	nothing := inventory.Reports[1]
	if nothing.Evidence != protocol.LifecycleEvidenceNone || nothing.OperationID != "" {
		t.Fatalf("empty topic = %+v", nothing)
	}

	again := n.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{
		{TopicID: "tpc_done"},
	}})
	if len(again.Reports) != 1 || again.Reports[0].Seq != 2 {
		t.Fatalf("second snapshot = %+v", again.Reports)
	}
}

// A node restarted onto an empty runtime home — moved to a new data root —
// still holds custody of the topic's operations but neither its VM nor its
// snapshot. The reconnect report fails it by name, with the way back, and
// carries no observation of disks that are not there.
func TestLifecycleInventoryNamesASandboxTheRuntimeHomeNoLongerHolds(t *testing.T) {
	t.Parallel()

	n, custody, _, checkout := boundNode(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_moved", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_moved", "ready")
	awaitCustodySettled(t, custody, "tpc_moved")
	// A later operation's terminal evidence — a Stop that finished, its report
	// undelivered — carries a cleanup proof, a retained state and a digest,
	// none of which stands once the environment is gone.
	if err := custody.Accept("tpc_moved", node.Acceptance{
		OperationID: "opn_2", Kind: string(protocol.OperationSuspend), Generation: 1, Revision: 2,
		Daemon: "ins_gone", Status: node.AcceptanceRunning,
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := custody.Complete("tpc_moved", node.LastApplied{
		OperationID: "opn_2", Generation: 1, Revision: 2, Outcome: string(protocol.OperationSucceeded),
		Retained: string(protocol.LifecycleStopped), Digest: "sha256:stale", RelayProxy: &protocol.RelayProxyStatus{},
		Cleanup:   &protocol.CleanupAck{TopicID: "tpc_moved", OperationID: "opn_2", Generation: 1, CompletedAt: time.Now().UTC()},
		AppliedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("complete: %v", err)
	}

	restarted := nodeWith(t, node.Config{})
	restarted.UseSandbox(newRecordingSandbox(), catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	restarted.UseLifecycleCustody(&node.AcceptanceStore{Dir: custody.Dir}, (&lifecycleSink{}).announce)
	// The prepared marks live in the state directory and survive the move.
	preparedMarks(t, restarted, "tpc_moved")
	sandboxStores(t, restarted)
	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	inventory := restarted.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{
		{TopicID: "tpc_moved", Generation: 1},
		{TopicID: "tpc_never_here", Generation: 1},
	}})
	if len(inventory.Reports) != 2 {
		t.Fatalf("reports = %+v", inventory.Reports)
	}
	moved := inventory.Reports[0]
	if moved.Evidence != protocol.LifecycleEvidenceNone || moved.Failure == nil || moved.SandboxStorage != nil ||
		moved.Outcome != protocol.OperationFailed || moved.OperationID != "opn_2" {
		t.Fatalf("moved topic = %+v failure %+v", moved, moved.Failure)
	}
	if moved.Cleanup != nil || moved.Retained != "" || moved.Digest != "" || moved.RelayProxy != nil {
		t.Fatalf("a missing environment still reported its last operation's cleanup %+v, retained %q, digest %q, relay proxy %+v",
			moved.Cleanup, moved.Retained, moved.Digest, moved.RelayProxy)
	}
	if moved.Failure.Category != protocol.FailurePlacement || moved.Failure.Code != "environment_missing" {
		t.Errorf("failure = %+v, want a placement environment_missing failure", moved.Failure)
	}
	for _, want := range []string{protocol.SandboxResourceIdentity("tpc_moved", 1), "runtime home", "Destroy & recreate"} {
		if !strings.Contains(moved.Failure.Message, want) {
			t.Errorf("failure message %q does not mention %q", moved.Failure.Message, want)
		}
	}
	// What the hub makes of it, through its own reducer: a settled record
	// fails with the named failure, and a hub still waiting on opn_2 fails
	// that operation with it rather than completing it.
	reconcile := lifecycle.Reconcile{
		Daemon: moved.Daemon, Seq: moved.Seq, OperationID: moved.OperationID,
		Outcome: lifecycle.Status(moved.Outcome), Retained: lifecycle.State(moved.Retained),
		Digest: moved.Digest, Cleanup: moved.Cleanup, Evidence: lifecycle.Evidence(moved.Evidence),
		Generation: moved.Generation,
		Failure: &lifecycle.Failure{
			Category: string(moved.Failure.Category), Code: moved.Failure.Code, Message: moved.Failure.Message,
			Generation: moved.Failure.Generation,
		},
	}
	settled, changed, err := lifecycle.ApplyReconcile(lifecycle.Record{State: lifecycle.StateStopped, Generation: 1}, reconcile)
	if err != nil || !changed || settled.State != lifecycle.StateFailed || settled.Failure == nil ||
		settled.Failure.Code != "environment_missing" || settled.Failure.Message != moved.Failure.Message {
		t.Fatalf("hub on a settled record: %+v failure %+v, %v", settled, settled.Failure, err)
	}
	waiting := lifecycle.Record{State: lifecycle.StateReady, Generation: 1, Op: &lifecycle.Operation{
		ID: "opn_2", Kind: lifecycle.KindSuspend, Origin: lifecycle.StateReady, Status: lifecycle.StatusRunning, Generation: 1,
	}}
	failed, _, err := lifecycle.ApplyReconcile(waiting, reconcile)
	if err != nil || failed.State != lifecycle.StateFailed || failed.Op == nil || failed.Op.Status != lifecycle.StatusFailed ||
		failed.Op.Failure == nil || failed.Op.Failure.Message != moved.Failure.Message {
		t.Fatalf("hub waiting on opn_2: state %s, operation %+v, %v", failed.State, failed.Op, err)
	}

	// A topic this node never ran is not this node's loss to report.
	if never := inventory.Reports[1]; never.Evidence != protocol.LifecycleEvidenceNone || never.Failure != nil {
		t.Errorf("uncustodied topic = %+v failure %+v", never, never.Failure)
	}
}

// A command a dead daemon left running and accepted custody this daemon failed
// to start are process_lost; running custody this daemon owns is not judged at
// all because progress reports own it.
func TestLifecycleInventoryJudgesDeadDaemonsAndSkipsItsOwnWork(t *testing.T) {
	t.Parallel()

	n, store, _, checkout := boundNode(t)
	if err := store.Accept("tpc_lost", node.Acceptance{
		OperationID: "opn_old", Kind: "prepare", Generation: 3,
		Daemon:     "ins_a_daemon_that_died",
		AcceptedAt: time.Date(2026, time.August, 24, 11, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("seed dead custody: %v", err)
	}
	if err := store.Accept("tpc_unstarted", node.Acceptance{
		OperationID: "opn_unstarted", Kind: "prepare", Generation: 4,
		Daemon:     n.InstanceID(),
		AcceptedAt: time.Date(2026, time.August, 24, 11, 1, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("seed this daemon's accepted residue: %v", err)
	}
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_mine", OperationID: "opn_live", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}

	inventory := n.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{
		{TopicID: "tpc_lost"},
		{TopicID: "tpc_unstarted"},
		{TopicID: "tpc_mine"},
	}})
	if len(inventory.Reports) != 2 {
		t.Fatalf("reports = %+v, want dead and unstarted custody", inventory.Reports)
	}
	lost := inventory.Reports[0]
	if lost.TopicID != "tpc_lost" || lost.OperationID != "opn_old" ||
		lost.Outcome != protocol.OperationFailed || lost.Generation != 3 ||
		lost.Failure == nil || lost.Failure.Code != "process_lost" {
		t.Fatalf("lost = %+v failure %+v", lost, lost.Failure)
	}
	unstarted := inventory.Reports[1]
	if unstarted.TopicID != "tpc_unstarted" || unstarted.OperationID != "opn_unstarted" ||
		unstarted.Outcome != protocol.OperationFailed || unstarted.Generation != 4 ||
		unstarted.Failure == nil || unstarted.Failure.Code != "process_lost" {
		t.Fatalf("unstarted = %+v failure %+v", unstarted, unstarted.Failure)
	}
}

// Resources without custody are legacy — they prove some preparation once
// finished and nothing else.
func TestLifecycleInventoryCallsUncustodiedResourcesLegacy(t *testing.T) {
	t.Parallel()

	n, custody, sink, checkout := boundNode(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_old", OperationID: "opn_old", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept recreate: %v", err)
	}
	if report := awaitTerminalLifecycleReport(t, sink); report.Status != protocol.OperationSucceeded {
		t.Fatalf("recreate report = %+v", report)
	}
	if preparation, found := n.TopicPreparation("tpc_old"); !found || preparation.Status != "ready" {
		t.Fatalf("recreate preparation = %+v, found %v", preparation, found)
	}
	if err := os.Remove(filepath.Join(custody.Dir, "tpc_old.json")); err != nil {
		t.Fatalf("remove custody to model legacy resources: %v", err)
	}

	inventory := n.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{
		{TopicID: "tpc_old"},
	}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceLegacy {
		t.Fatalf("reports = %+v, want legacy", inventory.Reports)
	}
}

// The success report carries the profile as the project declared it — a
// custom image with its harnesses — so the hub's durable copy is the
// declaration, not the resolved default.
func TestTheSuccessReportCarriesTheDeclaredProfile(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)

	checkout := sandboxedCheckoutWithConfig(t,
		"image: ghcr.io/acme/dev:1\nharnesses:\n  - claude-code\n")
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_declared", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout,
		Profile: protocol.ExecutionProfile{
			Image: "ghcr.io/acme/dev:1", Harnesses: []protocol.Harness{protocol.HarnessClaudeCode},
		},
		ProfileHash:            "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	awaitPrep(t, n, "tpc_declared", "ready")
	awaitCustodySettled(t, store, "tpc_declared")

	deadline := time.Now().Add(5 * time.Second)
	for {
		reports := sink.all()
		if len(reports) > 0 && reports[len(reports)-1].Status == protocol.OperationSucceeded {
			profile := reports[len(reports)-1].Profile
			if profile == nil || profile.Image != "ghcr.io/acme/dev:1" ||
				len(profile.Harnesses) != 1 || profile.Harnesses[0] != protocol.HarnessClaudeCode {
				t.Fatalf("profile = %+v", profile)
			}
			for _, report := range reports[:len(reports)-1] {
				if report.Profile != nil {
					t.Fatalf("a non-terminal report carries the profile: %+v", report)
				}
			}

			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no success report: %+v", reports)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// SBX-18.3, the node's half: a restart reports no execution profile and no
// image digest, however the project's config has been edited since.
//
// The disk and the image behind it are what a restart keeps. It builds nothing
// and verifies no harness, so a profile on its success report would describe an
// environment a Destroy & recreate would make, not the one that is running —
// and the hub's copy of it is what later commands read.
func TestARestartReportsNoProfileAndNoDigestHoweverTheConfigMoved(t *testing.T) {
	t.Parallel()

	const topic = "tpc_restart_authority"
	n, _, sink, checkout := readyForRestart(t, topic, func(_ *recordingSandbox, checkout string) {
		// The project now declares another image and another harness. A
		// restart re-reads this on its way past, and must not report it.
		writeSandboxConfig(t, checkout,
			"image: ghcr.io/acme/dev:2\nharnesses:\n  - claude-code\n  - opencode\n")
	})
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_restart", Kind: protocol.OperationRestart,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept restart: %v", err)
	}

	report := awaitTerminalLifecycleReport(t, sink)
	if report.Status != protocol.OperationSucceeded {
		t.Fatalf("restart report = %+v, want succeeded", report)
	}
	if report.Profile != nil {
		t.Errorf("a restart claimed an execution profile: %+v", report.Profile)
	}
	if report.Digest != "" {
		t.Errorf("a restart claimed an image digest: %q", report.Digest)
	}
}

// SBX-04.2: a declared harness reaches the hub's durable profile only after a
// preparation that verified the executable is in the image.
//
// Verification is a precondition of success, not a value beside it: preparation
// checks every declared harness at its checking phase and fails if one is
// missing, so an image that does not carry what it declares never produces a
// success report at all — and the hub, which writes the profile only from one,
// never records a declaration nothing proved. That is the whole chain, and this
// is the link nothing exercised: the failure, and the profile that does not
// travel with it.
func TestAnImageThatLacksADeclaredHarnessNeverRecordsItsProfile(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	// The words the guest probe fails with when the image is not what it says.
	fake.prepareErr = errors.New(
		"the image does not carry what it declares: missing `opencode` (for the declared opencode harness) on PATH",
	)
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)

	checkout := sandboxedCheckoutWithConfig(t,
		"image: ghcr.io/acme/dev:1\nharnesses:\n  - opencode\n")
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_lying_image", OperationID: "opn_1", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout,
		Profile: protocol.ExecutionProfile{
			Image: "ghcr.io/acme/dev:1", Harnesses: []protocol.Harness{protocol.HarnessOpenCode},
		},
		ProfileHash:            "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}

	report := awaitTerminalLifecycleReport(t, sink)
	if report.Status != protocol.OperationFailed {
		t.Fatalf("report = %+v, want the preparation to have failed", report)
	}
	if report.Failure == nil || !strings.Contains(report.Failure.Message, "does not carry what it declares") {
		t.Fatalf("failure = %+v, want the image's broken declaration named", report.Failure)
	}
	// The profile is what later commands read. A failure carries
	// none, so a declaration nothing verified cannot become authority.
	if report.Profile != nil {
		t.Errorf("a failed preparation carried a profile: %+v", report.Profile)
	}
	if preparation, held := n.TopicPreparation("tpc_lying_image"); !held || preparation.Status != "failed" {
		t.Fatalf("preparation = %+v, %v; want failed", preparation, held)
	}
}

// TestAWithheldHarnessLoginSaysSoOnTheRecord: a project that claims a login's
// inject host with a secret of its own keeps the host — its explicit
// declaration outranks the harness default — and the topic is told so on the
// same two surfaces an undeclared value uses. That is the whole point of the
// precedence being a rule rather than an omission: a login that simply was not
// there is the silence this feature exists to end, so a withheld one is named,
// with the host and the secret that took it.
//
// The preparation succeeds: the project said how its topic signs in, and it
// does.
func TestAWithheldHarnessLoginSaysSoOnTheRecord(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})

	// The shape an operator on an API key writes, and the shape the e2e-vm
	// suite plants: a Claude Code topic whose own secret goes to Anthropic.
	checkout := sandboxedCheckoutWithConfig(t,
		"image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.secrets.env]\n  allow:\n    ANTHROPIC_API_KEY: [api.anthropic.com]\n")
	if err := os.WriteFile(filepath.Join(checkout, ".secrets.env"),
		[]byte("ANTHROPIC_API_KEY=sk-ant-the-real-thing\n"), 0o600); err != nil {
		t.Fatalf("write the secret source: %v", err)
	}

	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_withheld", OperationID: "opn_withheld", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}

	// No grant is composed for it, which is the behaviour the sentence
	// describes — asserted rather than inferred from the sentence.
	if grants := <-fake.oauth; len(grants) != 0 {
		t.Fatalf("OAuth grants = %+v, want none: the project claims the host", grants)
	}
	awaitPrep(t, n, "tpc_withheld", "ready")
	terminal := awaitTerminalLifecycleReport(t, sink)
	if terminal.Status != protocol.OperationSucceeded {
		t.Fatalf("status = %q, want the project's own key to be a working topic", terminal.Status)
	}

	want := "anthropic login not brokered: the project claims api.anthropic.com with its own secret (ANTHROPIC_API_KEY)"
	if !slices.Equal(terminal.Warnings, []string{want}) {
		t.Fatalf("warnings = %v, want exactly the withheld login's sentence", terminal.Warnings)
	}
	for _, report := range sink.all() {
		for _, warning := range report.Warnings {
			if strings.Contains(warning, "sk-ant-the-real-thing") {
				t.Fatalf("a warning carries a secret value: %q", warning)
			}
		}
	}
}

// SBX-04.9's warning half: a value in a project's secret sources that
// `secrets.allow` never declared is withheld, and the fact that it was reaches
// an operator rather than only this machine's log.
//
// It goes two places, both of which a client already reads: the operation's
// output tail, and the durable lifecycle record every progress report carries.
// The preparation still succeeds — a warning is not a failure — and neither
// surface carries the value, only the name.
func TestAnUndeclaredSourceValueWarnsOnTheRecordAndInTheTail(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(store, sink.announce)
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})

	// One declared name and one the sources hold but nothing declares.
	checkout := sandboxedCheckoutWithConfig(t,
		"secrets:\n  sources: [.secrets.env]\n  allow:\n    STRIPE_KEY: [api.stripe.com]\n")
	if err := os.WriteFile(filepath.Join(checkout, ".secrets.env"),
		[]byte("STRIPE_KEY=sk_live_the-real-thing\nPERSONAL_KEY=nobody-declared-this\n"), 0o600); err != nil {
		t.Fatalf("write the secret source: %v", err)
	}

	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_warned", OperationID: "opn_warned", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}

	// A warning does not fail the preparation.
	awaitPrep(t, n, "tpc_warned", "ready")
	terminal := awaitTerminalLifecycleReport(t, sink)
	if terminal.Status != protocol.OperationSucceeded {
		t.Fatalf("status = %q, want a warning not to fail the preparation", terminal.Status)
	}

	want := "PERSONAL_KEY is in this project's secret sources but not in secrets.allow, so it was not injected"
	if !slices.Equal(terminal.Warnings, []string{want}) {
		t.Fatalf("warnings = %v, want exactly the undeclared name's sentence", terminal.Warnings)
	}
	// The declared name is not warned about, and no report carries the value.
	for _, report := range sink.all() {
		for _, warning := range report.Warnings {
			if strings.Contains(warning, "nobody-declared-this") ||
				strings.Contains(warning, "sk_live_the-real-thing") {
				t.Fatalf("a warning carries a secret value: %q", warning)
			}
			if strings.Contains(warning, "STRIPE_KEY") {
				t.Errorf("the declared name was warned about: %q", warning)
			}
		}
	}

	// And the same sentence is in the operation's own output, which is where
	// somebody watching the preparation run sees it.
	output := n.OperationOutput()
	var view oplog.View
	deadline := time.Now().Add(10 * time.Second)
	for {
		var err error
		view, err = output.Read(protocol.TopicResourceIdentity("tpc_warned", 1), "opn_warned")
		if err != nil {
			t.Fatalf("read the operation output: %v", err)
		}
		if view.Finished || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !view.Finished {
		t.Fatal("the preparation ended but its output file is not finished")
	}
	var warned bool
	for _, event := range view.Events {
		if strings.Contains(event.Line, want) {
			warned = true
		}
		if strings.Contains(event.Line, "nobody-declared-this") {
			t.Fatalf("the output tail carries the undeclared value: %q", event.Line)
		}
	}
	if !warned {
		t.Errorf("the output tail never said what was withheld: %+v", view.Events)
	}

	// The warning ends with the operation that computed it. A second
	// operation on the same topic that never gets as far as reading the
	// project's config must not report the first one's — that would go on
	// naming a variable the operator may have since declared.
	// The restart dies in the host clone: this checkout is a plain directory,
	// not a git one, so `fetchHostClone` fails before the config is read at
	// all — which is the whole point, since that is the operation that could
	// have inherited a set it never recomputed.
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_warned", OperationID: "opn_second", Kind: protocol.OperationRestart,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept the second operation: %v", err)
	}
	second := awaitTerminalLifecycleReport(t, sink)
	if second.OperationID != "opn_second" {
		t.Fatalf("terminal report is for %q, want the second operation", second.OperationID)
	}
	if len(second.Warnings) != 0 {
		t.Errorf("the second operation inherited the first's warnings: %v", second.Warnings)
	}
}
