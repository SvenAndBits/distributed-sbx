#!/bin/sh
# The user the hub runs as and the directory its database lives in, and — on an
# upgrade alone — the restart of a unit the operator already has on.
#
# Nothing is started on a first install. The hub refuses to be useful until it
# has been told which origins the web app is served from, and starting it before
# that would only produce a daemon nobody can call. An upgrade is different: the
# operator has already made the decision, so a unit they have on is restarted on
# the new binary below, and one they left off is left off.
set -e

if ! getent passwd distributed-hub >/dev/null 2>&1; then
	useradd --system --home-dir /var/lib/distributed-hubd --create-home \
		--shell /usr/sbin/nologin \
		--comment "distributed-sbx hub daemon" distributed-hub
fi

# 0750: the database holds the operator's password hash, their GitHub token and
# every node's credential.
install -d -o distributed-hub -g distributed-hub -m 0750 /var/lib/distributed-hubd

# systemd's runtime directory, present while systemd is the running init. Asked
# before systemctl because on a machine without systemd the calls below fail and
# `set -e` would turn that into a failed install. The packaging test points this
# at a directory it made: CI runs in a container where the real one does not
# exist, and the upgrade branch is the subject there.
systemd_runtime="${DISTRIBUTED_SYSTEMD_RUNTIME_DIR:-/run/systemd/system}"

# Whether the operator has the unit on. The word, not the exit status:
# `is-enabled` prints `linked` and exits non-zero for a unit linked in by hand,
# and `distributed-hubd setup` reads it the same way. `is-active` counts a unit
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
# Avoid contacting a manager that another package may be re-executing in this
# transaction. An upgrade must reload the replaced unit before restarting it.
if [ -n "${2:-}" ] && [ -d "$systemd_runtime" ]; then
	systemctl daemon-reload

	# On an upgrade dpkg passes the version being replaced as the second
	# argument; a first install has none. A unit the operator has on comes back
	# on the new binary, and one they left off stays off. A restart that fails
	# is left to fail this script, so dpkg reports the daemon did not come back
	# rather than configuring the package around a service that is down.
	if unit_on distributed-hubd.service; then
		systemctl restart distributed-hubd.service
	fi
fi

# What to do next is for a first install alone: on an upgrade the unit is a
# service the operator already runs and this message would be false.
if [ -z "${2:-}" ]; then
	cat <<'EOF'

distributed-hubd is installed and is not running yet. It needs to be told where
the web app is served from before it will answer a browser:

  sudo distributed-hubd setup --service system \
    --origins https://app.example --public-url https://hub.example
  sudo journalctl -u distributed-hubd | grep 'shown once'   # the password, once
  sudo distributed-hubd password                            # or set one, if that is gone

The --service is worth typing: this package installs both the system unit and a
user one, and without it the choice falls to whoever is running the command.
The user unit is the other way to run a hub — for one person on one machine —
and it keeps its database under that person's home rather than here.

It speaks plain HTTP on loopback. Put a reverse proxy in front of it.

EOF
fi
