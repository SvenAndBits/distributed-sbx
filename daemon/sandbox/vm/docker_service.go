package vm

import (
	_ "embed"
	"strings"
)

// The managed image and the node upgrade together. Derivatives must retain the
// latest base contract; preparation never repairs an older guest in place.
const (
	ManagedSandboxContractVersion = "2"
	ManagedSandboxBaseVersion     = "2.3.0"
	ManagedSandboxInit            = "/usr/local/libexec/distributed-init"
	DockerWorkingMount            = "/var/lib/distributed-docker"
	DockerVolumesMount            = DockerWorkingMount + "/docker/volumes"
)

// DockerInitArgument is the single InitOptions.Args entry passed to
// ManagedSandboxInit on every boot, including restoration.
func DockerInitArgument(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}

//go:embed managed_contract.sh
var managedContractScript string

// ManagedDockerContractScript runs through root exec even when Docker is OFF.
// A derivative declares support through the marker and must keep the managed
// executables; successful readiness additionally proves its running services.
// packaging/sandbox-image/check.sh runs this same file inside a candidate image.
func ManagedDockerContractScript() string {
	return managedContractScript
}

// ManagedDockerReadinessScript waits for the bounded systemd start job when ON,
// then probes the actual engine and mounts. Failures include bounded service
// logs. The caller executes as root with a deadline longer than 320 seconds:
// the 30-second wait for systemd's control socket, three sequential 90-second
// service jobs — the storage verification, containerd and the engine — plus the
// 20-second engine probe.
func ManagedDockerReadinessScript(enabled bool) string {
	mode := "off"
	if enabled {
		mode = "on"
	}
	return ManagedDockerContractScript() + managedSystemdWait + "exec /usr/local/libexec/distributed-docker-check " + mode + "\n"
}

//go:embed managed_systemd_wait.sh
var managedSystemdWait string

// DockerHealthReasonLimit bounds the engine probe's failure as hubd stores it:
// one line for the status card, never a service journal.
const DockerHealthReasonLimit = 1 << 10

// DockerHealthReason is the probe failure an observation carries beside an
// unhealthy Health, kept to its last DockerHealthReasonLimit bytes — the tail
// is where the cause is, and the readiness script prefixes its own context.
func DockerHealthReason(err error) string {
	reason := err.Error()
	if len(reason) > DockerHealthReasonLimit {
		reason = reason[len(reason)-DockerHealthReasonLimit:]
	}
	return reason
}

// managedBaseVersionMarker prefixes the one line ManagedDockerContractScript
// prints: the guest's own base version, from
// /etc/distributed-sandbox/base-version. Marked rather than positional,
// because the readiness script appends commands of its own behind it.
const managedBaseVersionMarker = "distributed-base-version="

// ManagedSandboxGuestBaseVersion is the base version out of a contract
// script's output. Empty when the output does not carry the line — an older
// guest, or a boot that ran no managed contract at all — which is not a
// failure: the contract check itself already refused an image with no version
// file, and an absent answer leaves the hub's record alone.
func ManagedSandboxGuestBaseVersion(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if after, found := strings.CutPrefix(line, managedBaseVersionMarker); found {
			return strings.TrimSpace(after)
		}
	}

	return ""
}
