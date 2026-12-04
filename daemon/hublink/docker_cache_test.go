package hublink

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

func TestDockerCacheReporterRetainsLatestProjectReportAcrossConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	reporter := NewDockerCacheReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.DockerCacheReport{Project: 7, State: "building"})
	reporter.Report(protocol.DockerCacheReport{Project: 7, State: "current", GoldenID: "disk-1"})
	got := make(chan protocol.DockerCacheReport, 2)
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/project-docker-cache-reports" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		var report protocol.DockerCacheReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Error(err)
		}
		got <- report
		w.WriteHeader(http.StatusNoContent)
	}))
	select {
	case report := <-got:
		if report.Project != 7 || report.State != "current" || report.GoldenID != "disk-1" {
			t.Fatalf("snapshot = %+v", report)
		}
	case <-time.After(lifecycleTestTimeout):
		t.Fatal("cache report did not cross the tunnel")
	}
}
