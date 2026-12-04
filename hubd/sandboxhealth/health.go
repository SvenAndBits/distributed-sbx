// Package sandboxhealth reduces observed sandbox facts to one operator status.
package sandboxhealth

import (
	"fmt"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type Facts struct {
	Lifecycle      lifecycle.Record
	RelayExpected  bool
	RelayStale     bool
	Storage        protocol.TopicSandboxStorage
	GoogleRequired bool
	ImageTag       string
	BaseVersion    string
	ConfigPending  bool
}

// Summarize never interprets configured-off features as failures. The worst
// active issue wins, and incomplete observations never produce a green answer.
func Summarize(f Facts, away, googleReady bool) protocol.SandboxHealth {
	h := protocol.SandboxHealth{Status: "healthy", Issues: []protocol.SandboxHealthIssue{}, Revision: f.Lifecycle.Revision}
	add := func(key, source, severity, message string) {
		h.Issues = append(h.Issues, protocol.SandboxHealthIssue{Key: key, Source: source, Severity: severity, Message: message})
	}
	if away {
		add("node", "Node", "critical", "Node is unreachable.")
	}
	record := f.Lifecycle
	if record.State == lifecycle.StateFailed {
		message := "Sandbox environment failed."
		if record.Failure != nil {
			message = record.Failure.Message
		} else if record.Op != nil && record.Op.Failure != nil {
			message = record.Op.Failure.Message
		}
		add("sandbox", "Sandbox", "critical", message)
	}
	working := record.Op != nil && (record.Op.Status == lifecycle.StatusAccepted || record.Op.Status == lifecycle.StatusRunning)
	h.RelayWorking = working && record.Op.Kind == lifecycle.KindRearmRelay
	h.RelayRetryable = !away && record.State == lifecycle.StateReady && f.RelayExpected && !working
	// Age alone never clears evidence that retained data needs recovery.
	if observation := f.Storage.Observation; observation != nil {
		for _, disk := range []struct {
			key, name string
			value     protocol.SandboxDiskObservation
		}{{"root", "Root", observation.Root}, {"working", "Docker working", observation.Working}, {"volumes", "Docker volumes", observation.Volumes}} {
			if disk.value.NeedsRecovery {
				add("storage-"+disk.key, "Storage", "critical", disk.name+" disk requires recovery.")
			}
		}
	}
	switch record.State {
	case lifecycle.StateReady:
		if record.Op != nil && record.Op.Status == lifecycle.StatusFailed && record.Op.Kind != lifecycle.KindRearmRelay {
			message := "Sandbox operation failed."
			if record.Op.Failure != nil {
				message = record.Op.Failure.Message
			}
			add("operation", "Sandbox", "warning", message)
		}
		if f.ConfigPending {
			add("configuration", "Sandbox", "warning", "Project configuration changes are pending.")
		}
		if f.ImageTag != "" && f.BaseVersion != "" && f.ImageTag != f.BaseVersion {
			add("image", "Sandbox", "warning", fmt.Sprintf("Guest base %s, pinned %s.", f.BaseVersion, f.ImageTag))
		}
		if f.RelayExpected {
			if f.RelayStale {
				h.Status = "checking"
				add("relay-reading", "Relay", "warning", "Relay health is not current.")
			}
			switch {
			case record.RelayProxy == nil:
				h.Status = "checking"
			case !record.RelayProxy.Up:
				message := record.RelayProxy.Error
				if message == "" {
					message = "Guest relay proxy is not running."
				}
				add("relay", "Relay", "warning", message)
			case record.RelayProxy.Error != "":
				add("relay", "Relay", "warning", record.RelayProxy.Error)
			}
			if record.Op != nil && record.Op.Kind == lifecycle.KindRearmRelay && record.Op.Status == lifecycle.StatusFailed && !slices.ContainsFunc(h.Issues, func(i protocol.SandboxHealthIssue) bool { return i.Key == "relay" }) {
				message := "Relay maintenance failed."
				if record.Op.Failure != nil {
					message = record.Op.Failure.Message
				}
				add("relay", "Relay", "warning", message)
			}
		}
		observation := f.Storage.Observation
		if observation == nil {
			h.Status = "checking"
		} else {
			if f.Storage.Stale {
				h.Status = "checking"
				add("storage-reading", "Storage", "warning", "Storage health is not current.")
			}
			for _, disk := range []struct {
				key, name string
				value     protocol.SandboxDiskObservation
			}{{"root", "Root", observation.Root}, {"working", "Docker working", observation.Working}, {"volumes", "Docker volumes", observation.Volumes}} {
				// Unavailable also describes optional host-allocation metrics and
				// detached Docker disks. Only missing usage on an active disk
				// prevents us from establishing its current health.
				active := disk.key == "root" || observation.Docker != nil && observation.Docker.Applied.Enabled
				if active && disk.value.GuestUsedBytes == nil && disk.value.Unavailable != "" {
					add("storage-"+disk.key+"-unavailable", "Storage", "warning", disk.name+": "+disk.value.Unavailable)
				}
			}
			if f.Storage.Desired.Enabled {
				switch {
				case observation.Docker == nil:
					h.Status = "checking"
					add("docker", "Docker", "warning", "Docker health has not been reported.")
				case observation.Docker.Health == "preparing":
					h.Status = "checking"
				case observation.Docker.Health != "ready":
					message := observation.Docker.Reason
					if message == "" {
						message = "Docker is " + observation.Docker.Health + "."
					}
					add("docker", "Docker", "warning", message)
				}
			}
			if observation.UncleanShutdown {
				add("unclean-shutdown", "Storage", "warning", "Unclean shutdown; disks require checking on next boot.")
			}
		}
		if f.Storage.RestartRequired && f.Storage.Applied != nil {
			add("storage-settings", "Docker", "warning", storageChanges(f.Storage.Desired, *f.Storage.Applied))
		}
		if f.GoogleRequired && !googleReady {
			add("google", "GCP auth", "warning", "Google authorization required.")
		}
		if record.Op != nil {
			for index, message := range record.Op.Warnings {
				add(fmt.Sprintf("preparation-%d", index), "Preparation", "warning", message)
			}
		}
	case lifecycle.StateStopped:
		h.Status = "stopped"
	case lifecycle.StatePreparing:
		h.Status = "preparing"
	case "":
		h.Status = "checking"
	}
	for _, issue := range h.Issues {
		if issue.Severity == "critical" {
			h.Status = "critical"
			break
		}
		h.Status = "limited"
	}
	slices.SortStableFunc(h.Issues, func(a, b protocol.SandboxHealthIssue) int {
		if a.Severity == b.Severity {
			return 0
		}
		if a.Severity == "critical" {
			return -1
		}
		return 1
	})
	return h
}

func storageChanges(desired, applied protocol.SandboxDockerSettings) string {
	var changes []string
	if desired.Enabled != applied.Enabled {
		if desired.Enabled {
			changes = append(changes, "Docker on")
		} else {
			changes = append(changes, "Docker off")
		}
	}
	const gib = 1024 * 1024 * 1024
	for _, disk := range []struct {
		name          string
		before, after int64
	}{
		{"root", applied.Capacities.RootBytes, desired.Capacities.RootBytes},
		{"working data", applied.Capacities.WorkingBytes, desired.Capacities.WorkingBytes},
		{"volumes", applied.Capacities.VolumeBytes, desired.Capacities.VolumeBytes},
	} {
		if disk.before != disk.after {
			changes = append(changes, fmt.Sprintf("%s %.0f GiB → %.0f GiB", disk.name, float64(disk.before)/gib, float64(disk.after)/gib))
		}
	}
	return "Restart to apply: " + strings.Join(changes, ", ")
}
