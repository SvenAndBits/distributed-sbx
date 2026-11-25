#!/bin/sh
# The user the system unit runs as and what it needs, and — on an upgrade alone
# — the restart of a unit the operator already has on.
#
# Nothing is enabled or started on a first install. Which unit a machine wants —
# the user one or the system one — is a decision only the operator can make, and
# a package that starts a daemon at install time makes it for them. An upgrade
# is different: the operator has already made the decision, so a unit they have
# on is restarted on the new binary below, and one they left off is left off.
set -e

if ! getent passwd distributed >/dev/null 2>&1; then
	useradd --system --home-dir /var/lib/distributed --create-home \
		--shell /usr/sbin/nologin \
		--comment "distributed-sbx node" distributed
fi

# Its home holds its credential and, by default, its repository checkouts, and
# the sandbox runtime keeps every topic VM's state under it. The runtime itself
# is the package's, at /usr/lib/distributed/runtime, where the system unit
# points MICROSANDBOX_FFI_PATH and MSB_PATH.
install -d -o distributed -g distributed -m 0750 /var/lib/distributed

# /dev/kvm, if this machine has one. A sandboxed topic is a microVM and the user
# the system unit runs as has to be able to open the device — existing is not
# enough, and the failure without it is a permission error from inside libkrun
# several minutes into a topic that looked healthy.
#
# Here rather than as `SupplementaryGroups=kvm` in the unit, which was the other
# option and is the wrong one: systemd refuses to start a unit naming a group
# that does not exist, so a machine with no virtualisation — a container host, a
# cloud guest without nested KVM — would have its node stop starting at all
# because of a capability it never asked for. This is conditional and a no-op
# there instead.
#
# A node running as a person is that person's own to fix; `distributed-node
# sandbox-capability` names this group when the device cannot be opened.
if getent group kvm >/dev/null 2>&1; then
	if ! usermod -aG kvm distributed; then
		echo "warning: could not put the distributed user in the kvm group." >&2
		echo "A sandboxed topic will not boot on the system unit until it is." >&2
	fi
fi

# systemd's runtime directory, present while systemd is the running init. Asked
# before systemctl because on a machine without systemd the calls below fail and
# `set -e` would turn that into a failed install. The packaging test points this
# at a directory it made: CI runs in a container where the real one does not
# exist, and the upgrade branch is the subject there.
systemd_runtime="${DISTRIBUTED_SYSTEMD_RUNTIME_DIR:-/run/systemd/system}"

# Whether the operator has the unit on. The word, not the exit status:
# `is-enabled` prints `linked` and exits non-zero for a unit linked in by hand,
# and `distributed-node setup` reads it the same way. `is-active` counts a unit
# coming up, reloading, going down or failed as on, because `Restart=always` is
# taking it back.
unit_on() {
	case "$(systemctl is-enabled "$1" 2>/dev/null || true)" in
	enabled | enabled-runtime | linked | linked-runtime) return 0 ;;
	esac
	case "$(systemctl is-active "$1" 2>/dev/null || true)" in
	active | activating | reloading | deactivating | failed) return 0 ;;
	esac
	return 1
}

# A first install starts no unit, and systemd discovers the new unit on demand.
# Do not contact its manager then: installing libpam-systemd can also upgrade
# systemd, whose package asynchronously re-executes PID 1 during this transaction.
# An upgrade must reload the replaced unit before restarting it.
if [ -n "${2:-}" ] && [ -d "$systemd_runtime" ]; then
	systemctl daemon-reload

	# On an upgrade dpkg passes the version being replaced as the second
	# argument; a first install has none. A unit the operator has on comes back
	# on the new binary, and one they left off stays off. A restart that fails
	# is left to fail this script, so dpkg reports the daemon did not come back
	# rather than configuring the package around a service that is down.
	if unit_on distributed-node.service; then
		systemctl restart distributed-node.service
	fi
fi

# What to do next is for a first install alone: on an upgrade the unit is a
# service the operator already runs and this message would be false.
if [ -z "${2:-}" ]; then
	cat <<'EOF'

distributed-node is installed and is not running yet. Pick a unit:

  as you (recommended — the agent gets your keys, your logins, your checkouts):
    distributed-node setup --service user --project-dir ~/projects

  as a machine that is a node and nothing else:
    sudo distributed-node setup --service system --project-dir /var/lib/distributed/projects

Then claim it, with a token from the hub's Nodes screen — or with nothing at all
if the hub is on this machine, in which case it is found on loopback:

  distributed-node enroll --hub wss://hub.example/enroll --enroll-token enr_...

with sudo if you chose the system unit above — that daemon runs as its own user
out of /var/lib/distributed, and the credential has to be written there.

The sandbox runtime came with this package, so nothing needs building to run
topics in microVMs instead of on this machine. Ask what this node can do, as the
user the node runs as:

  distributed-node sandbox-capability

EOF
fi
