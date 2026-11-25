#!/bin/bash
set -euo pipefail
file_limit=$1
task_limit=$2
stack_limit=$3

# Only a pending service needs a startup profile. Never signal a different PID
# or a daemon that has already completed startup.
systemctl show docker.service --property=MainPID,ActiveState,SubState,Result,ExecMainStartTimestampMonotonic
state=$(systemctl show docker.service --property=ActiveState --value)
if [[ $state != activating ]]; then
  echo "Docker startup profile: service is $state, no signal sent"
  exit 0
fi
pid=$(systemctl show docker.service --property=MainPID --value)
[[ $pid =~ ^[1-9][0-9]*$ ]] || { echo 'Docker startup profile: MainPID unavailable'; exit 1; }
[[ $(cat "/proc/$pid/comm") == dockerd ]] || { echo 'Docker startup profile: MainPID is not dockerd'; exit 1; }
/usr/bin/dockerd --version

# Current Docker documents nonterminating SIGUSR1 stack dumps:
# https://docs.docker.com/engine/daemon/logs/#force-a-stack-trace-to-be-logged
# Verify the actual process has installed a SIGUSR1 handler before signalling.
mask=$(awk '$1 == "SigCgt:" { print $2 }' "/proc/$pid/status")
usr1=$(kill -l USR1)
(( (16#$mask & (1 << (usr1 - 1))) != 0 )) || { echo 'Docker startup profile: SIGUSR1 handler absent'; exit 1; }

# Replay after an existing cursor so a fast dump cannot race journal admission.
cursor=$(journalctl --no-pager -u docker.service -n 1 --show-cursor -o cat | sed -n 's/^-- cursor: //p')
[[ -n $cursor ]] || { echo 'Docker startup profile: journal cursor unavailable'; exit 1; }
coproc JOURNAL { exec journalctl --no-pager -u docker.service --after-cursor="$cursor" --follow -o cat; }
journal_pid=$JOURNAL_PID
journal_fd=${JOURNAL[0]}
cleanup() {
  result=$?
  trap - EXIT
  if kill -TERM "$journal_pid"; then
    if wait "$journal_pid"; then
      :
    else
      status=$?
      # SIGTERM is the expected result of stopping this owned follower.
      if [[ $status != 143 ]]; then
        echo "Docker startup profile: journal follower exited $status" >&2
        result=1
      fi
    fi
  else
    echo 'Docker startup profile: could not stop journal follower' >&2
    result=1
    if wait "$journal_pid"; then :; else echo "Docker startup profile: journal wait exited $?" >&2; fi
  fi
  exit "$result"
}
trap cleanup EXIT
kill -USR1 "$pid"
echo "Docker startup profile: SIGUSR1 sent to systemd MainPID=$pid"

# An explicit allowlist excludes environ, cmdline, descriptors and process
# configuration. Each read and the task count are bounded; unavailable fields
# are reported (threads may exit while the observation is collected).
for file in status stat sched schedstat io wchan syscall stack; do
  echo "--- /proc/$pid/$file (at most $file_limit bytes) ---"
  if head -c "$file_limit" "/proc/$pid/$file"; then :; else echo "unavailable: /proc/$pid/$file"; fi
  echo
done
tasks=0
for task in /proc/"$pid"/task/*; do
  tasks=$((tasks + 1))
  if (( tasks > task_limit )); then
    echo "Docker startup profile: task inventory limited to $task_limit"
    break
  fi
  for file in stat schedstat io wchan syscall stack; do
    echo "--- $task/$file (at most $file_limit bytes) ---"
    if head -c "$file_limit" "$task/$file"; then :; else echo "unavailable: $task/$file"; fi
    echo
  done
done

# Docker announces the completed stack file in its journal. Wait for that event,
# not for a guessed file-write delay; the SDK bounds this whole observation.
dump=
while IFS= read -r -u "$journal_fd" line; do
  printf '%s\n' "$line"
  if [[ $line == *'goroutine stacks written to '* ]]; then
    dump=${line#*goroutine stacks written to }
    dump=${dump%%\"*}
    break
  fi
done
# Accept only Docker's documented dump artifact, never an arbitrary log path.
case "$dump" in
  /run/docker/goroutine-stacks-*.log|/var/run/docker/goroutine-stacks-*.log) ;;
  *) echo "Docker startup profile: stack dump event missing or unexpected path: $dump"; exit 1 ;;
esac
[[ -f $dump && ! -L $dump ]] || { echo 'Docker startup profile: stack dump is not a regular file'; exit 1; }
size=$(stat -c %s "$dump")
echo "--- $dump ($size bytes) ---"
if (( size > stack_limit )); then
  head -c "$stack_limit" "$dump"
  echo "Docker startup profile: stack dump exceeds $stack_limit bytes; incomplete"
  exit 1
fi
cat "$dump"
journalctl --no-pager -b -u docker.service -u containerd.service -u distributed-docker-storage.service -n 80 --output=short-monotonic
