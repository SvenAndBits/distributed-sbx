package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	fleetRPC "github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestFleetAgentTimedPermitStartsAtDecisionAndExpires(t *testing.T) {
	t.Parallel()
	f := newFleetAgentFixture(t)
	socket := f.socket(t)
	answer := f.sign(t, socket)
	f.wait(t)
	requests := f.requests()
	if len(requests) != 1 {
		t.Fatalf("requests: %+v", requests)
	}
	decisionTime := f.h.when.Load().Add(time.Minute)
	f.h.when.Store(&decisionTime)
	f.h.call(http.MethodPost, "/api/fleet/requests/"+requests[0].ID+"/decision", map[string]string{"decision": "timed"}, http.StatusNoContent, nil)
	f.answer(t, answer, http.StatusOK)
	beforeExpiry := decisionTime.Add(15*time.Minute - time.Second)
	f.h.when.Store(&beforeExpiry)
	f.answer(t, f.sign(t, socket), http.StatusOK)
	atExpiry := decisionTime.Add(15 * time.Minute)
	f.h.when.Store(&atExpiry)
	answer = f.sign(t, socket)
	f.wait(t)
	requests = f.requests()
	if len(requests) != 1 {
		t.Fatalf("expired permit did not request approval: %+v", requests)
	}
	end := atExpiry.Add(store.DefaultFleetApprovalLifetime)
	f.h.when.Store(&end)
	f.h.api.WakeFleetRequests()
	f.answer(t, answer, http.StatusConflict)
}

func TestFleetApprovalCancelledSigningRequestRollsBackBusyDecision(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"once", "timed", "topic"} {
		t.Run(decision, func(t *testing.T) {
			const timeout = 10 * time.Second
			const signingTransactions = 2 // Request creation and its first pending recheck.
			f := newFleetAgentFixture(t)
			socket := f.socket(t)
			// Preserve an unrelated existing Topic permit while cancelling this
			// attempt; deleting permits after a failed decision is not a valid fix.
			otherTopic := "fleet-unrelated-permit"
			if _, err := f.h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: otherTopic, NodeID: f.node.Record.ID, Name: "Unrelated", Dir: "/work"}, "other-prepare", store.ExecutionProfile{}); err != nil {
				t.Fatal(err)
			}
			inventory, err := f.h.store.FleetInventory(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.h.store.SetTopicFleetShare(t.Context(), inventory.Revision, otherTopic, f.machine.ID, store.FleetApproval); err != nil {
				t.Fatal(err)
			}
			other := f.h.database.Raw(t)
			if _, err := other.ExecContext(t.Context(), "INSERT INTO fleet_permits(topic_id,machine_id,kind) VALUES(?,?,'topic')", otherTopic, f.machine.ID); err != nil {
				t.Fatal(err)
			}

			signStarted := make(chan (<-chan struct{}), 1)
			signHandled := make(chan struct{})
			reports := f.h.api.ReportsForConnection(f.node)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/fleet-agent/sign" {
					signStarted <- r.Context().Done()
					defer close(signHandled)
				}
				reports.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), f.node.Record.ID)))
			}))
			t.Cleanup(server.Close)
			guarded := make(chan (<-chan struct{}), signingTransactions+1)
			f.h.fleet.mu.Lock()
			f.h.fleet.connectionApplyDone = guarded
			f.h.fleet.mu.Unlock()
			ctx, cancelSign := context.WithCancel(t.Context())
			defer cancelSign()
			signRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/fleet-agent/sign", bytes.NewReader(fleetPayload(t, fleetRPC.SignRequest{SocketID: socket, MachineID: f.machine.ID, Data: f.data})))
			if err != nil {
				t.Fatal(err)
			}
			signResult := make(chan error, 1)
			go func() {
				response, err := server.Client().Do(signRequest)
				if response != nil {
					_ = response.Body.Close()
				}
				signResult <- err
			}()
			var signDone <-chan struct{}
			select {
			case signDone = <-signStarted:
			case <-time.After(timeout):
				t.Fatal("sign request did not reach the node report handler")
			}
			// Both the creation transaction and the immediate pending recheck must
			// precede the operator decision; observe the real connection guard.
			for range signingTransactions {
				select {
				case done := <-guarded:
					if done != signDone {
						t.Fatal("unexpected signing transaction context")
					}
				case <-time.After(timeout):
					t.Fatal("sign did not enter its pending recheck")
				}
			}
			f.wait(t)
			requests := f.requests()
			if len(requests) != 1 {
				t.Fatalf("pending precondition: %+v", requests)
			}
			writer, err := other.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback() }()
			if _, err := writer.ExecContext(t.Context(), "UPDATE fleet_settings SET revision=revision WHERE id=1"); err != nil {
				t.Fatal(err)
			}
			operatorRequest, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.h.url+"/api/fleet/requests/"+requests[0].ID+"/decision", bytes.NewReader([]byte(`{"decision":"`+decision+`"}`)))
			if err != nil {
				t.Fatal(err)
			}
			operatorRequest.Header.Set("Authorization", "Bearer "+f.h.token)
			operatorRequest.Header.Set("Origin", appOrigin)
			operatorRequest.Header.Set("Content-Type", "application/json")
			operatorResult := make(chan fleetSignAnswer, 1)
			go func() {
				response, err := f.h.client.Do(operatorRequest)
				if err != nil {
					operatorResult <- fleetSignAnswer{err: err}
					return
				}
				defer func() { _ = response.Body.Close() }()
				body, err := io.ReadAll(response.Body)
				operatorResult <- fleetSignAnswer{status: response.StatusCode, body: body, err: err}
			}()
			select {
			case <-guarded:
			case <-time.After(timeout):
				t.Fatal("operator decision did not enter the guarded SQLite transaction")
			}
			if f.h.fleet.mu.TryLock() {
				f.h.fleet.mu.Unlock()
				t.Fatal("operator decision released its guard while SQLite's writer was locked")
			}
			cancelSign()
			select {
			case <-signDone:
			case <-time.After(timeout):
				t.Fatal("signing HTTP context did not cancel")
			}
			// Release SQLite immediately after the signing HTTP lifetime ends. Do
			// not wait for the decision context's asynchronous watcher: the store's
			// final gate must reject the dead attempt regardless of scheduling.
			if err := writer.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case result := <-operatorResult:
				if result.err != nil || result.status != http.StatusConflict || !bytes.Contains(result.body, []byte(store.ErrFleetRequestGone.Error())) {
					t.Fatalf("cancelled decision: status=%d err=%v body=%s", result.status, result.err, result.body)
				}
			case <-time.After(timeout):
				t.Fatal("cancelled decision did not return an operator response")
			}
			select {
			case err := <-signResult:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("sign cancellation: %v", err)
				}
			case <-time.After(timeout):
				t.Fatal("cancelled sign client did not finish")
			}
			select {
			case <-signHandled:
			case <-time.After(timeout):
				t.Fatal("cancelled sign handler did not clean up its pending request")
			}
			var permits, pending int
			if err := other.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM fleet_permits WHERE topic_id=? AND machine_id=?),
			(SELECT count(*) FROM fleet_pending_requests WHERE id=?)`, f.open.TopicID, f.machine.ID, requests[0].ID).Scan(&permits, &pending); err != nil {
				t.Fatal(err)
			}
			if permits != 0 || pending != 0 {
				t.Fatalf("cancelled attempt retained authority: permits=%d pending=%d", permits, pending)
			}
			var kind string
			var expiry sql.NullString
			if err := other.QueryRowContext(t.Context(), "SELECT kind,expires_at FROM fleet_permits WHERE topic_id=? AND machine_id=?", otherTopic, f.machine.ID).Scan(&kind, &expiry); err != nil {
				t.Fatal(err)
			}
			if kind != "topic" || expiry.Valid {
				t.Fatalf("unrelated permit changed: kind=%q expiry=%v", kind, expiry)
			}
		})
	}
}
