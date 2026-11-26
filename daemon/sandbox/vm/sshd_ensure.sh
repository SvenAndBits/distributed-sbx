# Ensures the node-managed guest sshd (IDL 0109). Run as guest root by the
# node under the topic's lock; idempotent, so it runs on every connect. Every
# input comes from the environment the node sets (sshd.go names them), except
# session.env, which arrives on standard input.
set -eu
dir=$DISTRIBUTED_SSHD_DIR
run=$DISTRIBUTED_SSHD_RUN
user=$DISTRIBUTED_SSHD_USER
limit=$DISTRIBUTED_SSHD_KEY_LIMIT
key=$DISTRIBUTED_SSHD_AUTHORIZED_KEY
shadow=$DISTRIBUTED_SSHD_SHADOW

# sshd is optional for an image; its absence has its own status, which the
# node maps to ErrGuestSSHDMissing.
sshd=$(command -v sshd) || { echo 'sshd not found on PATH' >&2; exit 69; }
command -v ssh-keygen >/dev/null || { echo 'ssh-keygen not found on PATH; install openssh-client in the image' >&2; exit 1; }
# The session entry is a ForceCommand, which turns every subsystem into a
# command, so SFTP runs through the image's sftp-server binary, not internal-sftp.
sftp=
for candidate in /usr/lib/openssh/sftp-server /usr/libexec/openssh/sftp-server /usr/libexec/sftp-server "${sshd%/*}/../libexec/sftp-server"; do
  if [ -x "$candidate" ]; then sftp=$candidate; break; fi
done
[ -n "$sftp" ] || { echo "sftp-server not found beside $sshd; install openssh-sftp-server in the image" >&2; exit 1; }

# sshd runs without PAM and then refuses every login of an account whose shadow
# password field starts with `!`, which useradd writes by default. Its own
# status, which the node maps to ErrGuestSSHDUserLocked. A system without a
# shadow file has no locked field.
if [ -e "$shadow" ]; then
  password=$(awk -F: -v user="$user" '$1 == user { print $2 }' "$shadow")
  case "$password" in
    '!'*) echo "the login user $user is locked in $shadow" >&2; exit 78 ;;
  esac
fi

# root in the guest. sshd StrictModes requires the directory and every file it
# reads as the login user (authorized_keys) to be owned by root or that user
# and not group- or world-writable.
owner=$(id -u)
group=$(id -g "$user")
umask 022
# Defend the root-owned directory against a planted symlink.
[ ! -L "$dir" ] || { echo "$dir is a symbolic link" >&2; exit 1; }
mkdir -p "$dir"
chown "$owner" "$dir"
chmod 755 "$dir"
# Temporary files hold credentials until they are renamed into place. One left
# by an ensure that was killed is removed here; the topic's lock keeps any other
# ensure from using the directory. The trap removes this run's on any exit.
rm -f "$dir"/.next.*
tmp=
trap '[ -z "$tmp" ] || rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

# write <file> <mode> <group> <content>: atomic replace, never truncated in place.
write() {
  tmp=$(mktemp "$dir/.next.XXXXXX")
  printf '%s' "$4" >"$tmp"
  chown "$owner:$3" "$tmp"
  chmod "$2" "$tmp"
  mv -f "$tmp" "$1"
}

# Generated once per guest disk: kept across restarts, new after Destroy & recreate.
host=$dir/ssh_host_ed25519_key
if [ ! -s "$host" ] || [ ! -s "$host.pub" ]; then
  rm -f "$host" "$host.pub"
  ssh-keygen -q -t ed25519 -N '' -C '' -f "$host"
fi
ln -sfn "$sftp" "$dir/sftp-server"

keys=$dir/authorized_keys
[ -e "$keys" ] || : >"$keys"
current=$(cat "$keys")
if [ -n "$key" ] && ! grep -qxF -- "$key" "$keys"; then
  # Newest last; the cap drops the oldest lines.
  current=$(printf '%s\n%s\n' "$current" "$key" | sed '/^$/d' | tail -n "$limit")
fi
write "$keys" 644 "$(id -g)" "${current:+$current
}"

# Read by the session entry as the login user: root-owned, group-readable by
# the user's primary group only.
write "$dir/session" 755 "$(id -g)" "$DISTRIBUTED_SSHD_SESSION"
# session.env from standard input; its size proves the node sent all of it.
# mktemp creates the file 0600: it becomes readable by the user's group only
# once it holds all of session.env, just before it replaces the previous one.
tmp=$(mktemp "$dir/.next.XXXXXX")
cat >"$tmp"
if [ "$(wc -c <"$tmp" | tr -d ' ')" != "$DISTRIBUTED_SSHD_SESSION_BYTES" ]; then
  echo "session.env arrived incomplete; expected $DISTRIBUTED_SSHD_SESSION_BYTES bytes" >&2
  exit 1
fi
chown "$owner:$group" "$tmp"
chmod 640 "$tmp"
mv -f "$tmp" "$dir/session.env"

config=$dir/sshd_config
changed=0
if ! printf '%s' "$DISTRIBUTED_SSHD_CONFIG" | cmp -s - "$config"; then
  tmp=$(mktemp "$dir/.next.XXXXXX")
  printf '%s' "$DISTRIBUTED_SSHD_CONFIG" >"$tmp"
  chmod 644 "$tmp"
  "$sshd" -t -f "$tmp" || { echo 'sshd rejected the node-written configuration' >&2; exit 1; }
  mv -f "$tmp" "$config"
  changed=1
fi

# sshd's log since this ensure began: its own file in tests, the unit's
# journal otherwise. The journal is read after the cursor of its last entry
# taken here, not by time: --since has one-second resolution and would include
# an earlier ensure's lines from the same second. A unit without entries has no
# cursor, and then all of its journal is new.
cursor=
if [ "${DISTRIBUTED_SSHD_DIRECT-}" != 1 ]; then
  cursor=$(journalctl -n0 --show-cursor -u distributed-sshd.service --no-pager | sed -n 's/^-- cursor: //p')
fi
sshd_log() {
  if [ "${DISTRIBUTED_SSHD_DIRECT-}" = 1 ]; then
    cat "$run/sshd.log"
  elif [ -n "$cursor" ]; then
    journalctl -u distributed-sshd.service --after-cursor "$cursor" --no-pager
  else
    journalctl -u distributed-sshd.service --no-pager
  fi
}
# A process in the guest, such as one running as the login user, can bind the
# reserved port before sshd does. sshd then cannot listen; the error says so.
refused() {
  log=$(sshd_log 2>&1 || true)
  case "$log" in
    *'Address already in use'*)
      echo "sshd cannot listen on 127.0.0.1:$DISTRIBUTED_SSHD_PORT: another process in the sandbox holds the port" >&2 ;;
    *) echo "$1" >&2 ;;
  esac
  printf '%s\n' "$log" >&2
  exit 1
}
# sshd writes its pid file after it binds its listener, on the first start and
# again after a SIGHUP re-exec: the file's presence means the port accepts.
# A failed bind shows only in sshd's log: in direct mode sshd has already forked
# and the script cannot see it exit; under systemd-run (-D, no fork) it ends the
# transient unit, whose status systemd-run does not wait for.
pidfile=$run/sshd.pid
listening() {
  i=0
  until [ -s "$pidfile" ]; do
    i=$((i + 1))
    [ "$i" -le 100 ] || refused 'sshd did not write its pid file within 10 seconds'
    case "$(sshd_log 2>/dev/null || true)" in
      *'Cannot bind any address'*) refused 'sshd could not bind its listener' ;;
    esac
    sleep 0.1
  done
}
if [ -s "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then
  if [ "$changed" = 1 ]; then
    pid=$(cat "$pidfile")
    rm -f "$pidfile"
    kill -HUP "$pid"
    listening
  fi
else
  rm -f "$pidfile"
  if [ "${DISTRIBUTED_SSHD_DIRECT-}" = 1 ]; then
    # Tests only: no systemd, sshd daemonises itself.
    mkdir -p "$run"
    : >"$run/sshd.log"
    "$sshd" -f "$config" -E "$run/sshd.log"
  else
    # The privilege separation directory sshd requires when it runs as root.
    mkdir -p /run/sshd
    systemd-run --quiet --collect --unit distributed-sshd -p RuntimeDirectory="${run##*/}" "$sshd" -D -e -f "$config"
  fi
  listening
fi
echo "distributed-sshd-host-key=$(cat "$host.pub")"
