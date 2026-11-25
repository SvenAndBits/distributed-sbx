#!/usr/bin/env bash
# The node's and the hubd's maintainer scripts, run the way dpkg runs them.
#
# dpkg calls prerm for a removal and again for an upgrade. A prerm that disables
# the unit on upgrade is a package update that silently ends an operator's
# daemon: the postinstall enables nothing, so nothing turns it back on. That
# branch — and the postinstall's answer to it, a restart of a unit the operator
# has on and of nothing else — is the subject here.
#
# The scripts ask `[ -d /run/systemd/system ]` before touching systemctl, and CI
# runs in a container with no systemd. They read the path
# `DISTRIBUTED_SYSTEMD_RUNTIME_DIR` first for exactly that reason; this test
# points it at a directory it made, so the branches run rather than fall through
# the guard. Everything else — the scripts, their argument handling, the calls
# they make — is real.
set -euo pipefail

root="$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d)"
cleanup() {
	rm -rf "$tmp"
}
trap cleanup EXIT
mkdir -p "$tmp/bin" "$tmp/run"

# The subject of every assertion: what dpkg ran, in order. is-enabled and
# is-active print a word and exit a status, both from the environment, because
# the scripts read the word — `linked` is on while is-enabled exits non-zero for
# it. The rest succeed and are recorded.
cat >"$tmp/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${SYSTEMCTL_LOG:?}"
case "${1:-}" in
is-enabled)
	printf '%s\n' "${SYSTEMCTL_ENABLED:-enabled}"
	exit "${SYSTEMCTL_ENABLED_STATUS:-0}"
	;;
is-active)
	printf '%s\n' "${SYSTEMCTL_ACTIVE:-active}"
	exit "${SYSTEMCTL_ACTIVE_STATUS:-0}"
	;;
esac
exit 0
EOF

# The postinstall's own preconditions, which are not what this test is about:
# the users exist, so no useradd or usermod runs, and the directories it would
# make are not made on the machine running the suite.
cat >"$tmp/bin/getent" <<'EOF'
#!/usr/bin/env bash
case "${1:-} ${2:-}" in
"passwd distributed" | "passwd distributed-hub") exit 0 ;;
esac
exit 1
EOF

for command in install useradd usermod; do
	cat >"$tmp/bin/$command" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
done
chmod +x "$tmp/bin/"*

# CI's BASH_ENV resets PATH whenever a Bash child starts, and the fake systemctl
# is a Bash child this test finds through PATH.
export BASH_ENV=

# Whether a log holds a call that changes the unit rather than asking about it.
# `daemon-reload` and the is-* questions are not among them.
mutated() {
	grep -Eq '(^| )(enable|start|restart|disable|stop)( |$)' "$1"
}

# The nfpm configs are what dpkg will run. A test of a script nothing ships
# passes whatever it asserts.
for name in node hubd; do
	for script in postinstall preremove; do
		if ! grep -q "scripts/$name-$script.sh" "$root/packaging/nfpm/$name.yaml"; then
			echo "packaging/nfpm/$name.yaml does not name packaging/scripts/$name-$script.sh" >&2
			exit 1
		fi
	done
done

# one is one package's answers: a removal disables an enabled unit and only an
# enabled one, and an upgrade restarts a unit that is on and only one that is.
one() {
	local name="$1"
	local unit="distributed-$name.service"
	local prerm="$root/packaging/scripts/$name-preremove.sh"
	local postinst="$root/packaging/scripts/$name-postinstall.sh"
	local log out

	# An upgrade leaves the unit alone. Disabling it here is the bug this
	# guards: the postinstall that follows enables nothing, so the daemon
	# would stay off.
	log="$tmp/$name-upgrade.log"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		PATH="$tmp/bin:$PATH" sh "$prerm" upgrade 2.0.0
	if mutated "$log"; then
		echo "$name prerm on upgrade changed $unit: $(cat "$log")" >&2
		exit 1
	fi

	# A removal does disable a unit that is on.
	log="$tmp/$name-remove.log"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=enabled SYSTEMCTL_ENABLED_STATUS=0 \
		PATH="$tmp/bin:$PATH" sh "$prerm" remove
	if ! grep -qx "disable --now $unit" "$log"; then
		echo "$name prerm on remove did not disable an enabled $unit: $(cat "$log")" >&2
		exit 1
	fi

	# And leaves a unit that is off alone.
	log="$tmp/$name-remove-off.log"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=disabled SYSTEMCTL_ENABLED_STATUS=1 \
		PATH="$tmp/bin:$PATH" sh "$prerm" remove
	if grep -q "disable" "$log"; then
		echo "$name prerm on remove disabled a $unit the operator left off: $(cat "$log")" >&2
		exit 1
	fi

	# A first install starts nothing: dpkg passes no replaced version, and the
	# operator has not chosen a unit yet. The unit is given as enabled so a gate
	# that read the state alone, without the version, would restart it and fail.
	log="$tmp/$name-first.log"
	out="$tmp/$name-first.out"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=enabled SYSTEMCTL_ENABLED_STATUS=0 \
		SYSTEMCTL_ACTIVE=inactive SYSTEMCTL_ACTIVE_STATUS=3 \
		PATH="$tmp/bin:$PATH" sh "$postinst" configure >"$out"
	if [ -s "$log" ]; then
		echo "$name postinstall contacted systemd on a first install: $(cat "$log")" >&2
		exit 1
	fi

	# ...and tells the operator what to do, which an upgrade must not.
	if ! grep -q "is installed and is not running yet" "$out"; then
		echo "$name postinstall printed no first-install guidance" >&2
		exit 1
	fi

	# An upgrade restarts a unit the operator has enabled...
	log="$tmp/$name-upgrade-on.log"
	out="$tmp/$name-upgrade-on.out"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=enabled SYSTEMCTL_ENABLED_STATUS=0 \
		SYSTEMCTL_ACTIVE=inactive SYSTEMCTL_ACTIVE_STATUS=3 \
		PATH="$tmp/bin:$PATH" sh "$postinst" configure 1.0.0 >"$out"
	if ! grep -qx "restart $unit" "$log"; then
		echo "$name postinstall did not restart an enabled $unit on upgrade: $(cat "$log")" >&2
		exit 1
	fi
	if [ "$(head -n 1 "$log")" != daemon-reload ]; then
		echo "$name postinstall did not reload the replaced unit before restart: $(cat "$log")" >&2
		exit 1
	fi
	if grep -q "is installed and is not running yet" "$out"; then
		echo "$name postinstall told an upgrading operator the unit is not running" >&2
		exit 1
	fi

	# ...including one that is linked in by hand, which is on even though
	# is-enabled exits non-zero for it...
	log="$tmp/$name-upgrade-linked.log"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=linked SYSTEMCTL_ENABLED_STATUS=1 \
		SYSTEMCTL_ACTIVE=inactive SYSTEMCTL_ACTIVE_STATUS=3 \
		PATH="$tmp/bin:$PATH" sh "$postinst" configure 1.0.0 >/dev/null
	if ! grep -qx "restart $unit" "$log"; then
		echo "$name postinstall did not restart a linked $unit on upgrade: $(cat "$log")" >&2
		exit 1
	fi

	# ...and one that is running without being enabled, or has failed and is
	# being taken back by `Restart=always`...
	log="$tmp/$name-upgrade-active.log"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=disabled SYSTEMCTL_ENABLED_STATUS=1 \
		SYSTEMCTL_ACTIVE=active SYSTEMCTL_ACTIVE_STATUS=0 \
		PATH="$tmp/bin:$PATH" sh "$postinst" configure 1.0.0 >/dev/null
	if ! grep -qx "restart $unit" "$log"; then
		echo "$name postinstall did not restart a running $unit on upgrade: $(cat "$log")" >&2
		exit 1
	fi

	log="$tmp/$name-upgrade-failed.log"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=disabled SYSTEMCTL_ENABLED_STATUS=1 \
		SYSTEMCTL_ACTIVE=failed SYSTEMCTL_ACTIVE_STATUS=3 \
		PATH="$tmp/bin:$PATH" sh "$postinst" configure 1.0.0 >/dev/null
	if ! grep -qx "restart $unit" "$log"; then
		echo "$name postinstall did not restart a failed $unit on upgrade: $(cat "$log")" >&2
		exit 1
	fi

	# ...and starts nothing for a unit the operator left off.
	log="$tmp/$name-upgrade-off.log"
	: >"$log"
	DISTRIBUTED_SYSTEMD_RUNTIME_DIR="$tmp/run" SYSTEMCTL_LOG="$log" \
		SYSTEMCTL_ENABLED=disabled SYSTEMCTL_ENABLED_STATUS=1 \
		SYSTEMCTL_ACTIVE=inactive SYSTEMCTL_ACTIVE_STATUS=3 \
		PATH="$tmp/bin:$PATH" sh "$postinst" configure 1.0.0 >/dev/null
	if mutated "$log"; then
		echo "$name postinstall changed a $unit the operator left off: $(cat "$log")" >&2
		exit 1
	fi
}

one node
one hubd

echo "an upgrade keeps the node's and the hubd's units on, and a removal still turns them off"
