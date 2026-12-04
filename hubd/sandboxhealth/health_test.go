package sandboxhealth

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func healthyFacts() Facts {
	used := int64(128 * 1024 * 1024)
	return Facts{Lifecycle: lifecycle.Record{State: lifecycle.StateReady, Revision: 7}, Storage: protocol.TopicSandboxStorage{Observation: &protocol.SandboxStorageObservation{
		Root:    protocol.SandboxDiskObservation{GuestUsedBytes: &used, Unavailable: "runtime root allocation measurement unavailable"},
		Working: protocol.SandboxDiskObservation{Unavailable: "Docker working disk not provisioned"},
		Volumes: protocol.SandboxDiskObservation{Unavailable: "guest usage unavailable while detached"},
		Docker:  &protocol.SandboxDockerObservation{Health: "off"},
	}, Applied: &protocol.SandboxDockerSettings{}}}
}

func TestStorageHealthUsesActiveGuestMeasurementsNotOptionalAllocation(t *testing.T) {
	f := healthyFacts()
	if got := Summarize(f, false, true); got.Status != "healthy" || len(got.Issues) != 0 {
		t.Fatalf("normal Docker-off observation: %+v", got)
	}
	f.Storage.Desired.Enabled = true
	f.Storage.Applied.Enabled = true
	f.Storage.Observation.Docker = &protocol.SandboxDockerObservation{Health: "ready", Applied: *f.Storage.Applied}
	used := int64(0)
	f.Storage.Observation.Working = protocol.SandboxDiskObservation{GuestUsedBytes: &used, HostAllocatedBytes: &used}
	f.Storage.Observation.Volumes = protocol.SandboxDiskObservation{GuestUsedBytes: &used, HostAllocatedBytes: &used}
	if got := Summarize(f, false, true); got.Status != "healthy" {
		t.Fatalf("normal Docker-on observation: %+v", got)
	}
	f.Storage.Observation.Volumes.GuestUsedBytes = nil
	f.Storage.Observation.Volumes.Unavailable = "volume mount cannot be inspected"
	if got := Summarize(f, false, true); got.Status != "limited" || len(got.Issues) != 1 {
		t.Fatalf("missing active disk reading: %+v", got)
	}
	f.Storage.Desired.Enabled = false
	f.Storage.Observation.Docker.Applied.Enabled = false
	f.Storage.Observation.Volumes.NeedsRecovery = true
	if got := Summarize(f, false, true); got.Status != "critical" {
		t.Fatalf("disabled Docker hid retained data recovery: %+v", got)
	}
}

func TestWorstActiveIssueDeterminesUnifiedHealth(t *testing.T) {
	f := healthyFacts()
	if got := Summarize(f, false, true); got.Status != "healthy" || len(got.Issues) != 0 {
		t.Fatalf("healthy: %+v", got)
	}
	f.RelayExpected = true
	f.Lifecycle.RelayProxy = &protocol.RelayProxyStatus{Error: "Port 31000 is already in use."}
	f.Storage.Desired.Enabled = true
	f.Storage.Applied.Enabled = true
	f.Storage.Observation.Docker = &protocol.SandboxDockerObservation{Health: "unavailable", Reason: "Docker engine is not responding."}
	limited := Summarize(f, false, true)
	if limited.Status != "limited" || len(limited.Issues) != 2 || !limited.RelayRetryable {
		t.Fatalf("feature failures: %+v", limited)
	}
	f.Storage.Observation.Root.NeedsRecovery = true
	critical := Summarize(f, false, true)
	if critical.Status != "critical" || len(critical.Issues) != 3 || critical.Issues[0].Severity != "critical" {
		t.Fatalf("critical precedence: %+v", critical)
	}
	f.Storage.Stale = true
	if got := Summarize(f, false, true); got.Status != "critical" || got.Issues[0].Severity != "critical" {
		t.Fatalf("staleness cleared known critical evidence: %+v", got)
	}
	f.Storage.Stale = false
	f.Lifecycle.Op = &lifecycle.Operation{Kind: lifecycle.KindRearmRelay, Status: lifecycle.StatusRunning}
	retrying := Summarize(f, false, true)
	if retrying.Status != "critical" || len(retrying.Issues) != 3 || retrying.RelayRetryable || !retrying.RelayWorking {
		t.Fatalf("retry erased issues: %+v", retrying)
	}
	f = healthyFacts()
	f.RelayExpected = true
	f.Lifecycle.RelayProxy = &protocol.RelayProxyStatus{Up: true}
	if got := Summarize(f, false, true); got.Status != "healthy" || len(got.Issues) != 0 {
		t.Fatalf("recovered: %+v", got)
	}
}

func TestUnknownAndStoppedAreNeverInventedHealthy(t *testing.T) {
	f := healthyFacts()
	f.Storage.Observation = nil
	if got := Summarize(f, false, true); got.Status != "checking" {
		t.Fatalf("missing observation: %+v", got)
	}
	f = healthyFacts()
	f.RelayExpected = true
	if got := Summarize(f, false, true); got.Status != "checking" {
		t.Fatalf("missing proxy observation: %+v", got)
	}
	f.Lifecycle.RelayProxy = &protocol.RelayProxyStatus{Up: true}
	f.RelayStale = true
	if got := Summarize(f, false, true); got.Status != "limited" || len(got.Issues) != 1 {
		t.Fatalf("stale proxy: %+v", got)
	}
	f.Lifecycle.State = lifecycle.StateStopped
	f.Lifecycle.RelayProxy.Up = false
	if got := Summarize(f, false, true); got.Status != "stopped" || len(got.Issues) != 0 || got.RelayRetryable {
		t.Fatalf("intentionally stopped: %+v", got)
	}
	f = healthyFacts()
	if got := Summarize(f, true, true); got.Status != "critical" || got.Issues[0].Key != "node" {
		t.Fatalf("node unreachable: %+v", got)
	}
}

func TestDisabledFeaturesAndRenewalDoNotCreateFalseAlarms(t *testing.T) {
	f := healthyFacts()
	f.Storage.Observation.Docker = &protocol.SandboxDockerObservation{Health: "disabled"}
	if got := Summarize(f, false, false); got.Status != "healthy" {
		t.Fatalf("configured off: %+v", got)
	}
	f.GoogleRequired = true
	if got := Summarize(f, false, false); got.Status != "limited" || got.Issues[0].Key != "google" {
		t.Fatalf("required Google: %+v", got)
	}
	f.GoogleRequired = false
	f.RelayExpected = true
	f.Lifecycle.RelayProxy = &protocol.RelayProxyStatus{Up: true}
	f.Lifecycle.Op = &lifecycle.Operation{Kind: lifecycle.KindRearmRelay, Status: lifecycle.StatusRunning}
	if got := Summarize(f, false, true); got.Status != "healthy" || !got.RelayWorking {
		t.Fatalf("healthy maintenance: %+v", got)
	}
	f.Lifecycle.Op.Status = lifecycle.StatusFailed
	f.Lifecycle.Op.Failure = &lifecycle.Failure{Message: "Certificate renewal failed."}
	if got := Summarize(f, false, true); got.Status != "limited" || got.Issues[0].Key != "relay" {
		t.Fatalf("failed renewal with surviving proxy: %+v", got)
	}
}

func TestSavedSettingsImagePinAndBootWarningsReachBothSurfaces(t *testing.T) {
	f := healthyFacts()
	const gib = 1024 * 1024 * 1024
	f.Storage.Applied.Capacities.WorkingBytes = 32 * gib
	f.Storage.Desired.Capacities.WorkingBytes = 48 * gib
	f.Storage.RestartRequired = true
	f.BaseVersion = "2.0.0"
	f.ImageTag = "2.1.0"
	f.Lifecycle.Op = &lifecycle.Operation{Kind: lifecycle.KindPrepare, Status: lifecycle.StatusSucceeded, Warnings: []string{"A project secret was not injected."}}
	got := Summarize(f, false, true)
	if got.Status != "limited" || len(got.Issues) != 3 {
		t.Fatalf("settings and warnings: %+v", got)
	}
	if got.Issues[1].Message != "Restart to apply: working data 32 GiB → 48 GiB" {
		t.Fatalf("lost capacity diff: %+v", got.Issues)
	}
	f.BaseVersion = ""
	f.Storage.RestartRequired = false
	f.Lifecycle.Op.Warnings = nil
	if got := Summarize(f, false, true); got.Status != "healthy" {
		t.Fatalf("unreported version invented drift: %+v", got)
	}
}
