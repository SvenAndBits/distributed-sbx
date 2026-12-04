package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Archive is a filing flag: archiving a ready sandbox topic suspends it in the
// filing transaction and asks its node for nothing but that suspend.
func TestArchivingAReadySandboxSuspendsItWithoutACapture(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	var mu sync.Mutex
	var requests []string
	commands := make(chan protocol.LifecycleCommand, 4)
	node := h.online("filing node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/topic-lifecycle" {
			var command protocol.LifecycleCommand
			if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
				t.Error(err)
				return
			}
			commands <- command
			w.WriteHeader(http.StatusAccepted)
			if err := json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID}); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode([]protocol.Terminal{}); err != nil {
			t.Error(err)
		}
	}))
	h.sandboxedTopicOn(node.record.ID, "tpc_filed", "filed")
	ready, found, err := h.store.Lifecycle(t.Context(), "tpc_filed")
	if err != nil || !found || ready.State != lifecycle.StateReady {
		t.Fatalf("precondition: sandbox lifecycle = %+v, %v, %v", ready, found, err)
	}

	var view store.TopicView
	h.call(http.MethodPut, "/api/topic-views/"+node.record.ID+"/tpc_filed",
		map[string]any{"archived": true}, http.StatusOK, &view)
	if !view.Archived {
		t.Fatalf("after archiving: %+v", view)
	}

	var suspend protocol.LifecycleCommand
	for suspend.Kind != protocol.OperationSuspend {
		select {
		case suspend = <-commands:
		case <-t.Context().Done():
			t.Fatal("the node was never asked to suspend the archived sandbox")
		}
	}
	if suspend.TopicID != "tpc_filed" {
		t.Fatalf("suspend command = %+v", suspend)
	}
	filed, _, err := h.store.Lifecycle(t.Context(), "tpc_filed")
	if err != nil || filed.Op == nil || filed.Op.Kind != lifecycle.KindSuspend || filed.Op.ID != suspend.OperationID {
		t.Fatalf("filed lifecycle = %+v, %v", filed, err)
	}

	mu.Lock()
	asked := slices.Clone(requests)
	mu.Unlock()
	for _, request := range asked {
		if strings.Contains(request, "capture") || strings.Contains(request, "compact") || strings.HasSuffix(request, "/end") {
			t.Fatalf("archiving asked the node for %q; requests: %v", request, asked)
		}
	}
}

// Stop files a ready sandbox topic as stopped and suspends it; Start unfiles
// it and restarts it, because activation does not boot a VM (IDL 0106).
func TestStoppingAndStartingASandboxTopicRestartsIt(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("stopping node", catcher)
	h.sandboxedTopicOn(node.record.ID, "tpc_stop", "stop")
	ready, found, err := h.store.Lifecycle(t.Context(), "tpc_stop")
	if err != nil || !found || ready.State != lifecycle.StateReady {
		t.Fatalf("precondition: sandbox lifecycle = %+v, %v, %v", ready, found, err)
	}
	// The node may be handed a command more than once; find it by kind.
	await := func(kind protocol.OperationKind) protocol.LifecycleCommand {
		t.Helper()
		var found protocol.LifecycleCommand
		waitFor(t, "the node to be asked to "+string(kind)+" the topic", func() bool {
			for _, command := range catcher.caught() {
				if command.Kind == kind && command.TopicID == "tpc_stop" {
					found = command
					return true
				}
			}
			return false
		})
		return found
	}
	path := "/api/topic-views/" + node.record.ID + "/tpc_stop"

	var view store.TopicView
	h.call(http.MethodPut, path, map[string]any{"stopped": true}, http.StatusOK, &view)
	if !view.Stopped || view.Archived {
		t.Fatalf("after stopping: %+v", view)
	}
	suspend := await(protocol.OperationSuspend)
	absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	if code := postLifecycleReport(t, h.reports(node.record.ID), protocol.LifecycleProgressReport{
		TopicID: "tpc_stop", OperationID: suspend.OperationID, Generation: suspend.Generation,
		Daemon: "ins_" + node.record.ID, Seq: reportSequence.Add(1), Status: protocol.OperationSucceeded,
		Cleanup: &protocol.CleanupAck{
			TopicID: "tpc_stop", OperationID: suspend.OperationID, Generation: suspend.Generation, CompletedAt: time.Now(),
			Terminals: absent, VMs: absent, Snapshots: absent, Prepared: absent, Output: absent, Signing: absent,
			Sentinels: absent, Minted: absent, DockerWorking: absent, DockerVolumes: absent,
		},
	}); code != http.StatusNoContent {
		t.Fatalf("suspend report: status %d", code)
	}
	stopped, _, err := h.store.Lifecycle(t.Context(), "tpc_stop")
	if err != nil || stopped.State != lifecycle.StateStopped {
		t.Fatalf("stopped lifecycle = %+v, %v", stopped, err)
	}

	h.call(http.MethodPut, path, map[string]any{"stopped": false}, http.StatusOK, &view)
	if view.Stopped || view.Archived {
		t.Fatalf("after starting: %+v", view)
	}
	restart := await(protocol.OperationRestart)
	started, _, err := h.store.Lifecycle(t.Context(), "tpc_stop")
	if err != nil || started.Op == nil || started.Op.Kind != lifecycle.KindRestart || started.Op.ID != restart.OperationID {
		t.Fatalf("started lifecycle = %+v, %v", started, err)
	}
	h.settle(node.record.ID, "tpc_stop", restart.OperationID, restart.Generation)
	running, _, err := h.store.Lifecycle(t.Context(), "tpc_stop")
	if err != nil || running.State != lifecycle.StateReady || running.Op.Status != lifecycle.StatusSucceeded {
		t.Fatalf("running lifecycle = %+v, %v", running, err)
	}
}

// stopSettled stops a ready sandbox topic through the API and reports the
// suspend finished, the way its node does, leaving the topic stopped.
func stopSettled(h *hub, nodeID, topicID string) {
	h.t.Helper()

	fileSettled(h, nodeID, topicID, "stopped")
}

// fileSettled sets a topic's archived or stopped flag and settles the suspend
// that filing records, leaving the sandbox stopped.
func fileSettled(h *hub, nodeID, topicID, flag string) {
	h.t.Helper()

	h.call(http.MethodPut, "/api/topic-views/"+nodeID+"/"+topicID, map[string]any{flag: true}, http.StatusOK, nil)
	filed, _, err := h.store.Lifecycle(h.t.Context(), topicID)
	if err != nil || filed.Op == nil || filed.Op.Kind != lifecycle.KindSuspend {
		h.t.Fatalf("%s lifecycle = %+v, %v", flag, filed, err)
	}
	settleCleaned(h, nodeID, topicID, filed.Op.ID, filed.Op.Generation)
	stopped, _, err := h.store.Lifecycle(h.t.Context(), topicID)
	if err != nil || stopped.State != lifecycle.StateStopped {
		h.t.Fatalf("settled %s = %+v, %v", flag, stopped, err)
	}
}

// settleCleaned reports an operation that carries cleanup — a suspend or a
// recreate — finished with its cleanup acknowledged, the way a node does.
func settleCleaned(h *hub, nodeID, topicID, opID string, generation uint64) {
	h.t.Helper()

	absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	if code := postLifecycleReport(h.t, h.reports(nodeID), protocol.LifecycleProgressReport{
		TopicID: topicID, OperationID: opID, Generation: generation,
		Daemon: "ins_" + nodeID, Seq: reportSequence.Add(1), Status: protocol.OperationSucceeded,
		Cleanup: &protocol.CleanupAck{
			TopicID: topicID, OperationID: opID, Generation: generation, CompletedAt: time.Now(),
			Terminals: absent, VMs: absent, Snapshots: absent, Prepared: absent, Output: absent, Signing: absent,
			Sentinels: absent, Minted: absent, DockerWorking: absent, DockerVolumes: absent,
		},
	}); code != http.StatusNoContent {
		h.t.Fatalf("%s report: status %d", opID, code)
	}
}

// topicNotices is what the topic's notice list holds now.
func topicNotices(h *hub, topicID string) []api.NoticeView {
	h.t.Helper()

	var listed api.NoticesResponse
	h.call(http.MethodGet, "/api/topics/"+topicID+"/notices", nil, http.StatusOK, &listed)

	return listed.Notices
}

// Start replaces the VM the way Restart does, so a notice the old VM raised is
// closed once the node takes the restart.
func TestStartingAStoppedTopicClosesItsNoticesOnceTheNodeTakesTheRestart(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("starting node", catcher)
	h.sandboxedTopicOn(node.record.ID, "tpc_notice", "notice")
	stopSettled(h, node.record.ID, "tpc_notice")
	if status := postNotice(t, h.reports(node.record.ID), protocol.Notice{
		TopicID: "tpc_notice", Source: "ssh-agent", Key: "unavailable", Title: "Sandbox SSH agent unavailable", At: at(1),
	}); status != http.StatusNoContent {
		t.Fatalf("notice: status %d", status)
	}
	if len(topicNotices(h, "tpc_notice")) != 1 {
		t.Fatal("precondition: the stopped topic carries its notice")
	}

	h.call(http.MethodPut, "/api/topic-views/"+node.record.ID+"/tpc_notice", map[string]any{"stopped": false}, http.StatusOK, nil)

	waitFor(t, "the node to take the restart", func() bool {
		started, _, err := h.store.Lifecycle(t.Context(), "tpc_notice")
		if err != nil || started.Op == nil || started.Op.Kind != lifecycle.KindRestart {
			return false
		}
		for _, command := range catcher.caught() {
			if command.OperationID == started.Op.ID {
				return true
			}
		}
		return false
	})
	waitFor(t, "the topic's notices to close", func() bool { return len(topicNotices(h, "tpc_notice")) == 0 })
}

// A failed sandbox is only rebuilt by Destroy & recreate: Start files the
// topic as running again, issues no restart and leaves its notices standing.
func TestStartingAFailedTopicOnlyUnfilesIt(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("failed node", catcher)
	h.sandboxedTopicOn(node.record.ID, "tpc_failed", "failed")
	stopSettled(h, node.record.ID, "tpc_failed")
	stopped, _, err := h.store.Lifecycle(t.Context(), "tpc_failed")
	if err != nil {
		t.Fatal(err)
	}
	recreating, err := h.store.IntendLifecycle(t.Context(), "tpc_failed", lifecycle.KindRecreate, "opn_doomed", stopped.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.AbandonLifecycleOperation(t.Context(), "tpc_failed", recreating.Op.ID, lifecycle.Failure{
		Category: "infrastructure", Code: "lifecycle_not_started", Message: "the node refused", At: store.Stamp(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	failed, _, err := h.store.Lifecycle(t.Context(), "tpc_failed")
	if err != nil || failed.State != lifecycle.StateFailed {
		t.Fatalf("precondition: failed lifecycle = %+v, %v", failed, err)
	}
	if status := postNotice(t, h.reports(node.record.ID), protocol.Notice{
		TopicID: "tpc_failed", Source: "ssh-agent", Key: "unavailable", Title: "Sandbox SSH agent unavailable", At: at(1),
	}); status != http.StatusNoContent {
		t.Fatalf("notice: status %d", status)
	}
	commands := len(catcher.caught())

	var view store.TopicView
	h.call(http.MethodPut, "/api/topic-views/"+node.record.ID+"/tpc_failed", map[string]any{"stopped": false}, http.StatusOK, &view)

	if view.Stopped || view.Archived {
		t.Fatalf("after starting: %+v", view)
	}
	after, _, err := h.store.Lifecycle(t.Context(), "tpc_failed")
	if err != nil || after.State != lifecycle.StateFailed || after.Op == nil || after.Op.ID != failed.Op.ID || after.Revision != failed.Revision {
		t.Fatalf("starting a failed topic changed its lifecycle: %+v, %v; was %+v", after, err, failed)
	}
	if got := len(catcher.caught()); got != commands {
		t.Fatalf("starting a failed topic sent the node %d commands", got-commands)
	}
	if len(topicNotices(h, "tpc_failed")) != 1 {
		t.Fatal("starting a failed topic closed its notices")
	}
}

// A Start or Unarchive the sandbox's lifecycle refuses is a 409 that names
// what was refused and why, and leaves the topic filed as it was.
func TestARefusedStartOrUnarchiveSaysWhatWasRefusedAndWhy(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	// Enrolled and never connected: no command leaves the hub, so the
	// operations this test intends stay exactly where it puts them.
	nodeID := h.enroll("unreachable node").ID
	h.sandboxedTopicOn(nodeID, "tpc_busy", "busy")
	h.sandboxedTopicOn(nodeID, "tpc_shelf", "shelf")
	h.sandboxedTopicOn(nodeID, "tpc_limbo", "limbo")

	// Start while a restart is in progress.
	stopSettled(h, nodeID, "tpc_busy")
	busy, _, err := h.store.Lifecycle(t.Context(), "tpc_busy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.IntendLifecycle(t.Context(), "tpc_busy", lifecycle.KindRestart, "opn_busy_restart", busy.Revision); err != nil {
		t.Fatal(err)
	}
	var refusal struct{ Error string }
	h.call(http.MethodPut, "/api/topic-views/"+nodeID+"/tpc_busy", map[string]any{"stopped": false}, http.StatusConflict, &refusal)
	if want := "could not start the topic because its sandbox has a restart operation (opn_busy_restart) in progress — wait for it to finish, then start the topic again"; refusal.Error != want {
		t.Fatalf("busy Start refusal = %q, want %q", refusal.Error, want)
	}
	if view, err := h.store.TopicView(t.Context(), nodeID, "tpc_busy"); err != nil || !view.Stopped {
		t.Fatalf("after a refused Start the topic view is %+v, %v; want it still stopped", view, err)
	}

	// Unarchive while a restart is in progress.
	h.call(http.MethodPut, "/api/topic-views/"+nodeID+"/tpc_shelf", map[string]any{"archived": true}, http.StatusOK, nil)
	shelved, _, err := h.store.Lifecycle(t.Context(), "tpc_shelf")
	if err != nil || shelved.Op == nil {
		t.Fatalf("archived lifecycle = %+v, %v", shelved, err)
	}
	settleCleaned(h, nodeID, "tpc_shelf", shelved.Op.ID, shelved.Op.Generation)
	shelved, _, err = h.store.Lifecycle(t.Context(), "tpc_shelf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.IntendLifecycle(t.Context(), "tpc_shelf", lifecycle.KindRestart, "opn_shelf_restart", shelved.Revision); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPut, "/api/topic-views/"+nodeID+"/tpc_shelf", map[string]any{"archived": false}, http.StatusConflict, &refusal)
	if want := "could not unarchive the topic because its sandbox has a restart operation (opn_shelf_restart) in progress — wait for it to finish, then unarchive the topic again"; refusal.Error != want {
		t.Fatalf("busy Unarchive refusal = %q, want %q", refusal.Error, want)
	}
	if view, err := h.store.TopicView(t.Context(), nodeID, "tpc_shelf"); err != nil || !view.Archived {
		t.Fatalf("after a refused Unarchive the topic view is %+v, %v; want it still archived", view, err)
	}

	// Start after a Stop abandoned from a preparing origin: nothing is in
	// progress, and a restart does not start from preparing.
	limbo, _, err := h.store.Lifecycle(t.Context(), "tpc_limbo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.IntendLifecycle(t.Context(), "tpc_limbo", lifecycle.KindRestart, "opn_limbo_restart", limbo.Revision); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPut, "/api/topic-views/"+nodeID+"/tpc_limbo", map[string]any{"stopped": true}, http.StatusOK, nil)
	suspending, _, err := h.store.Lifecycle(t.Context(), "tpc_limbo")
	if err != nil || suspending.Op == nil || suspending.Op.Kind != lifecycle.KindSuspend || suspending.Op.Origin != lifecycle.StatePreparing {
		t.Fatalf("precondition: suspend from preparing = %+v, %v", suspending, err)
	}
	if _, err := h.store.AbandonLifecycleOperation(t.Context(), "tpc_limbo", suspending.Op.ID, lifecycle.Failure{
		Category: "infrastructure", Code: "lifecycle_not_started", Message: "the node refused", At: store.Stamp(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPut, "/api/topic-views/"+nodeID+"/tpc_limbo", map[string]any{"stopped": false}, http.StatusConflict, &refusal)
	if want := "could not start the topic because its sandbox is preparing and a restart starts only a ready or stopped sandbox"; refusal.Error != want {
		t.Fatalf("limbo Start refusal = %q, want %q", refusal.Error, want)
	}
}

// Restart is refused on a stopped topic: Start is how it runs again. A
// restart there would boot the VM with the topic still filed as stopped.
func TestRestartingAStoppedTopicIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("restart node", catcher)
	h.sandboxedTopicOn(node.record.ID, "tpc_rest", "rest")
	stopSettled(h, node.record.ID, "tpc_rest")
	stopped, _, err := h.store.Lifecycle(t.Context(), "tpc_rest")
	if err != nil {
		t.Fatal(err)
	}

	var refusal struct{ Error string }
	h.call(http.MethodPost, "/api/topics/tpc_rest/reset", map[string]any{"mode": "soft", "expectedRevision": stopped.Revision}, http.StatusConflict, &refusal)

	if want := "could not restart the topic because it is stopped — start the topic to run its sandbox again"; refusal.Error != want {
		t.Fatalf("refusal = %q, want %q", refusal.Error, want)
	}
	after, _, err := h.store.Lifecycle(t.Context(), "tpc_rest")
	if err != nil || after.Revision != stopped.Revision || after.State != lifecycle.StateStopped {
		t.Fatalf("a refused restart changed the lifecycle: %+v, %v", after, err)
	}
}

// Destroy & recreate boots a sandbox, so on a stopped topic it also starts the
// topic: the stopped flag clears with the recreate, the topic leaves the
// stopped lane, and its state follows the lifecycle back to ready.
func TestRecreatingAStoppedTopicStartsIt(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("recreating node", catcher)
	h.sandboxedTopicOn(node.record.ID, "tpc_rebuild", "rebuild")
	stopSettled(h, node.record.ID, "tpc_rebuild")
	stopped, _, err := h.store.Lifecycle(t.Context(), "tpc_rebuild")
	if err != nil {
		t.Fatal(err)
	}
	if view := h.overview(); len(view.Topics) != 1 || !view.Topics[0].Stopped {
		t.Fatalf("precondition: overview = %+v, want the topic in the stopped lane", view.Topics)
	}

	h.call(http.MethodPost, "/api/topics/tpc_rebuild/reset", map[string]any{"mode": "hard", "expectedRevision": stopped.Revision}, http.StatusNoContent, nil)

	var recreate protocol.LifecycleCommand
	waitFor(t, "the node to be asked to recreate the topic", func() bool {
		for _, command := range catcher.caught() {
			if command.Kind == protocol.OperationRecreate && command.TopicID == "tpc_rebuild" {
				recreate = command
				return true
			}
		}
		return false
	})
	if view := h.overview(); len(view.Topics) != 1 || view.Topics[0].Stopped || view.Topics[0].Archived {
		t.Fatalf("after the recreate the overview reads %+v; want the topic in the active lane", view.Topics)
	}
	if view, err := h.store.TopicView(t.Context(), node.record.ID, "tpc_rebuild"); err != nil || view.Stopped {
		t.Fatalf("after the recreate the topic view is %+v, %v; want it started", view, err)
	}

	settleCleaned(h, node.record.ID, "tpc_rebuild", recreate.OperationID, recreate.Generation)
	ready, _, err := h.store.Lifecycle(t.Context(), "tpc_rebuild")
	if err != nil || ready.State != lifecycle.StateReady || ready.Op == nil || ready.Op.Kind != lifecycle.KindRecreate {
		t.Fatalf("settled recreate = %+v, %v; want ready", ready, err)
	}
}

// Restart is refused on an archived topic whose suspend has settled: Unarchive
// and then Start is how it runs again. A restart there would boot the VM with
// the topic still filed as archived.
func TestRestartingAnArchivedTopicIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("restart node", catcher)
	h.sandboxedTopicOn(node.record.ID, "tpc_shelf", "shelf")
	fileSettled(h, node.record.ID, "tpc_shelf", "archived")
	archived, _, err := h.store.Lifecycle(t.Context(), "tpc_shelf")
	if err != nil {
		t.Fatal(err)
	}

	var refusal struct{ Error string }
	h.call(http.MethodPost, "/api/topics/tpc_shelf/reset", map[string]any{"mode": "soft", "expectedRevision": archived.Revision}, http.StatusConflict, &refusal)

	if want := "could not restart the topic because it is archived — unarchive and start the topic to run its sandbox again"; refusal.Error != want {
		t.Fatalf("refusal = %q, want %q", refusal.Error, want)
	}
	after, _, err := h.store.Lifecycle(t.Context(), "tpc_shelf")
	if err != nil || after.Revision != archived.Revision || after.State != lifecycle.StateStopped {
		t.Fatalf("a refused restart changed the lifecycle: %+v, %v", after, err)
	}
	if view, err := h.store.TopicView(t.Context(), node.record.ID, "tpc_shelf"); err != nil || !view.Archived {
		t.Fatalf("after the refused restart the topic view is %+v, %v; want it still archived", view, err)
	}
}

// Destroy & recreate boots a sandbox, so on an archived topic it also
// unarchives it: the archived flag clears with the recreate, and the topic
// leaves the archived lane.
func TestRecreatingAnArchivedTopicUnarchivesIt(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("recreating node", catcher)
	h.sandboxedTopicOn(node.record.ID, "tpc_unshelve", "unshelve")
	fileSettled(h, node.record.ID, "tpc_unshelve", "archived")
	archived, _, err := h.store.Lifecycle(t.Context(), "tpc_unshelve")
	if err != nil {
		t.Fatal(err)
	}
	if view := h.overview(); len(view.Topics) != 1 || !view.Topics[0].Archived {
		t.Fatalf("precondition: overview = %+v, want the topic in the archived lane", view.Topics)
	}

	h.call(http.MethodPost, "/api/topics/tpc_unshelve/reset", map[string]any{"mode": "hard", "expectedRevision": archived.Revision}, http.StatusNoContent, nil)

	waitFor(t, "the node to be asked to recreate the topic", func() bool {
		for _, command := range catcher.caught() {
			if command.Kind == protocol.OperationRecreate && command.TopicID == "tpc_unshelve" {
				return true
			}
		}
		return false
	})
	if view := h.overview(); len(view.Topics) != 1 || view.Topics[0].Stopped || view.Topics[0].Archived {
		t.Fatalf("after the recreate the overview reads %+v; want the topic in the active lane", view.Topics)
	}
	if view, err := h.store.TopicView(t.Context(), node.record.ID, "tpc_unshelve"); err != nil || view.Archived || view.Stopped {
		t.Fatalf("after the recreate the topic view is %+v, %v; want it unarchived", view, err)
	}
}
