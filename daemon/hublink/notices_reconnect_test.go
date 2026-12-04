package hublink

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// Hold an actual HTTP acknowledgment after the hub committed it but before the
// outbox discards its version. Reconnect cleanup and replay must win against that
// acknowledgment, even when the replay payload is byte-for-byte identical.
func TestNoticeReporterOldAcknowledgmentCannotConsumeReconnectReplay(t *testing.T) {
	for _, recovered := range []bool{false, true} {
		name := "active"
		if recovered {
			name = "recovered offline"
		}
		t.Run(name, func(t *testing.T) {
			db := storetest.Open(t)
			issued, err := db.CreateEnrollmentToken(t.Context(), store.TokenGrant{Uses: 1})
			if err != nil {
				t.Fatal(err)
			}
			enrolled, err := db.Enroll(t.Context(), issued.Token, protocol.EnrollRequest{Name: "notice fixture", Platform: "test"})
			if err != nil {
				t.Fatal(err)
			}
			nodeID := enrolled.Node.ID
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var notice protocol.Notice
				if err := json.NewDecoder(r.Body).Decode(&notice); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if err := db.RecordNotice(r.Context(), nodeID, notice); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			const wireTimeout = 10 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), wireTimeout)
			defer cancel()
			up := &tunnel.Uplink{}
			control := NewControl(up)
			// Retain the real control client and HTTP protocol, routing its socket
			// to this isolated hub store rather than an enrollment tunnel. The
			// node integration test covers the full WebSocket reconnect path.
			transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
			}}
			t.Cleanup(transport.CloseIdleConnections)
			control.client.Transport = transport
			reporter := NewNoticeReporter(ctx, control, up, nil)
			t.Cleanup(reporter.Close)
			oldAck, newAck, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			releaseOld := func() { releaseOnce.Do(func() { close(release) }) }
			defer releaseOld()
			calls := 0
			reporter.send = func(ctx context.Context, notice protocol.Notice) error {
				err := control.ReportNotice(ctx, notice)
				if err != nil {
					return err
				}
				calls++
				switch calls {
				case 1:
					close(oldAck)
					<-release
				case 2:
					close(newAck)
				default:
					t.Error("duplicate same-context notice delivery")
				}
				return nil
			}
			await := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-ctx.Done():
					t.Fatal("notice acknowledgment synchronization timed out")
				}
			}
			notice := protocol.Notice{Source: "oauth", Key: "grant-write-failed:claude", Title: "write failed", At: time.Now().UTC()}
			oldConnection, disconnect := context.WithCancel(ctx)
			reporter.Ready(oldConnection, []protocol.Notice{notice})
			await(oldAck)
			original := reporter.all()
			if len(original) != 1 {
				t.Fatal("precondition: acknowledged report is not held in flight")
			}
			disconnect()
			if err := db.ClearNodeNotices(ctx, nodeID); err != nil {
				t.Fatal(err)
			}
			if rows, err := db.NodeNotices(ctx, nodeID); err != nil || len(rows) != 0 {
				t.Fatalf("precondition: reconnect cleanup did not clear the old notice: %+v, %v", rows, err)
			}
			newConnection, disconnectNew := context.WithCancel(ctx)
			defer disconnectNew()
			if recovered {
				notice.Cleared = true
				reporter.Report(notice)
				reporter.Ready(newConnection, nil)
			} else {
				reporter.Ready(newConnection, []protocol.Notice{notice})
			}
			pending := reporter.all()
			if len(pending) != 1 || pending[0].version <= original[0].version {
				t.Fatal("new publication context retained the old acknowledgment's version")
			}
			reporter.Report(notice)
			if same := reporter.all(); len(same) != 1 || same[0].version != pending[0].version {
				t.Fatal("same-context duplicate unnecessarily replaced the pending event")
			}
			releaseOld()
			await(newAck)
			rows, err := db.NodeNotices(ctx, nodeID)
			if err != nil {
				t.Fatal(err)
			}
			if recovered {
				if len(rows) != 0 {
					t.Fatalf("old acknowledgment resurrected a recovered failure: %+v", rows)
				}
			} else if len(rows) != 1 || rows[0].Key != notice.Key || rows[0].Count != 1 {
				t.Fatalf("old acknowledgment consumed the reconnect replay: %+v", rows)
			}
		})
	}
}
