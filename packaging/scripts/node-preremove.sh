#!/bin/sh
# Stop what this package started, and leave everything it did not.
#
# dpkg runs a prerm for a removal and again for an upgrade. Only a removal turns
# the unit off: nothing turns it back on — the postinstall deliberately enables
# nothing, because which unit a machine wants is the operator's decision — so a
# prerm that disables on upgrade makes a package update end the daemon and leave
# it ended. The postinstall restarts a unit the operator has on; this leaves its
# enablement alone so there is still one to restart.
#
# Asked only if it is actually enabled, so a removal on a machine that ran the
# user unit — or never enabled anything — is not a failed removal.
#
# The state stays: /var/lib/distributed holds checkouts and the credential the
# hub issued this node, and removing a package is not a request to throw away
# work. A machine that is really finished with is one `userdel -r` away.
set -e

# systemd's runtime directory, present while systemd is the running init. Asked
# before systemctl because on a machine without systemd `systemctl disable
# --now` fails and `set -e` would turn that into a failed removal. The packaging
# test points this at a directory it made: CI runs in a container where the real
# one does not exist, and the removal branch is part of what it asserts.
systemd_runtime="${DISTRIBUTED_SYSTEMD_RUNTIME_DIR:-/run/systemd/system}"

# Asked by exit status here, unlike the postinstall's word-based check: this
# branch removes the package, and a state `disable` will not act on — a unit
# linked in by hand is the one — must be left alone rather than fail the removal.
if [ "${1:-}" = remove ] && [ -d "$systemd_runtime" ] &&
	systemctl is-enabled distributed-node.service >/dev/null 2>&1; then
	systemctl disable --now distributed-node.service
fi
