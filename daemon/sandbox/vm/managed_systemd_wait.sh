# Guest exec can answer before PID 1 opens its control socket. distributed-init
# requires a fresh /run tmpfs, so the socket cannot be left over from a previous
# boot. Before the bus exists there is no systemd readiness signal to wait on.
i=0
until [ -S /run/systemd/private ]; do
  i=$((i + 1))
  [ "$i" -le 300 ] || { echo 'managed sandbox: systemd control socket absent after 30 seconds' >&2; exit 1; }
  sleep 0.1
done
