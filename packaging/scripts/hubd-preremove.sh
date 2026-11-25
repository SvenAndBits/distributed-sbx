#!/bin/sh
# Stop the hub, and leave its database where it is.
#
# dpkg runs a prerm for a removal and again for an upgrade. Only a removal turns
# the unit off: nothing turns it back on — the postinstall deliberately enables
# nothing, because which unit a machine wants is the operator's decision — so a
# prerm that disables on upgrade makes a package update end the daemon and leave
# it ended. The postinstall restarts a unit the operator has on; this leaves its
# enablement alone so there is still one to restart.
#
# /var/lib/distributed-hubd is the operator's password, their linked account and
# every node's credential. Removing the package does not throw that away — a
# reinstall on top of it comes back as the same hub, with the same nodes still
# enrolled.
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
	systemctl is-enabled distributed-hubd.service >/dev/null 2>&1; then
	systemctl disable --now distributed-hubd.service
fi
