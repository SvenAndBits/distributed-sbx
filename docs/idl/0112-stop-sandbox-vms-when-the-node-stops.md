# Stop sandbox VMs when the node stops

Status: accepted 2026-11-26

## The Problem

The packaged node ran its sandbox VMs in its own systemd cgroup with the default `KillMode`, so
every `systemctl restart`, package upgrade and reboot sent SIGTERM to every VM process at once and
then killed the rest. Guests did not shut down: writes still in the guest's page cache were lost,
and on one machine a file the guest had just written came back empty and its sshd host key was
regenerated. After the restart the node found each such topic as a stopped VM without a snapshot,
restored nothing for it, and the hub went on showing it ready while it refused terminals. The
product owner decided that a topic whose VM is down after a node restart or a reboot appears as
Stopped with Start, like after an operator Stop, that an orderly node stop loses no sandbox data,
and that a disk the operator ordered destroyed never comes back.

## Options Considered

- **Stop every running VM when the node receives SIGTERM, the way the idle stop does, and report
  each topic stopped. At startup, report a stopped VM that the topic's prepared mark and lifecycle
  custody prove to be a whole sandbox as stopped.**
- Keep the VMs running across a node restart and adopt them again. The manager already reattaches
  running VMs (`vm.Manager.Reconcile`, `attach`), and VMs are created detached. It was rejected:
  - It does not help a reboot or a crash of the host, which end the VMs anyway, so the startup
    classification and an orderly stop are needed regardless.
  - Under systemd the VMs live in the unit's delegated cgroup. Keeping them needs
    `KillMode=process`, which systemd discourages and which leaves processes the next instance does
    not own in the unit, or moving them out of the unit's cgroup, which ADR 0038's delegation does
    not allow.
  - Terminal PTYs, the SSH agent bridge, the guest API listener, relay targets and minted-secret
    rotation live in the node process; adopted VMs come back without terminals, and a package
    upgrade would leave guests running against the previous runtime and guest layer.

## Rationale

An orderly stop is the only option that covers restart, upgrade and reboot alike, and it reuses the
idle stop, whose stopped state the hub already shows with Start (IDL 0106). Its cost is the boot on
the next Start; a stop and capture takes about two seconds per VM on the test machine.

## Consequences

- `node.Node.StopSandboxes` runs when `serve` returns, before the hub link closes. For every ready
  topic, in parallel, it ends the topic's terminals and SSH, calls `Manager.Archive` (guest
  shutdown, capture into the snapshot group, removal of the sandbox, release of the Docker disk
  reservation; the Docker working disk is kept, as after an idle stop) and sends the idle-stop
  report. `node.ShutdownStopBudget` bounds all VM stops together, at 60 seconds on Linux and 8
  seconds on macOS; the node then waits at most 5 seconds for the hub to acknowledge the reports.
  From the first call the node takes no lifecycle command; the API drops such a request without an
  answer, which hubd treats as an undelivered command and delivers again after the node reconnects.
  A command accepted before the first call runs to its end within the budget, and its topic is
  stopped after it. A second SIGTERM or Ctrl-C ends the stop and the report wait at once; the VMs
  still running are killed with the node and handled at the next start as below.
- The systemd units set `KillMode=mixed` (SIGTERM to the node alone, SIGKILL to what is left once it
  exits) and `TimeoutStopSec=120`, which covers the stop budget, the report wait and the node's own
  teardown. They are ordered `After=distributed-hubd.service`, so a node and hubd on one machine
  stop node first. `NoNewPrivileges` and the rest of ADR 0059's hardening are unchanged. `systemctl
  restart`, the `.deb` postinst and `distributed-doctor update` already wait for the stop.
- A VM that does not stop within the budget is left running when the node exits and is killed by
  systemd. So is every VM when the node itself is killed, crashes or loses power. At the next start
  `node.Node.stoppedAsArchived` decides: a stopped VM without a snapshot whose generation has a
  prepared mark, is the generation lifecycle custody last accepted and has no deletion fence comes
  back archived, and the hub shows it Stopped; Start runs the soft reset, which captures the stopped
  VM's disk and boots it. Any other stopped VM without a snapshot is dropped and logged as before. A
  topic deletion fences the generation and a hard reset clears the mark before either removes
  anything. A recreate's old-generation cleanup deletes the old VM before it clears that
  generation's mark and sets no fence; it is safe because lifecycle custody already accepted the
  newer generation, so the old one is not the generation custody last accepted. An interrupted
  delete or rebuild therefore never comes back: `vm.Reconciliation` still reports such a VM only as
  `Stopped`, and `TestEachHalfOfAnInterruptedDeleteRecoversOnTheNextStart` is unchanged.
- Known limit, older than this change: `vm.Manager.delete` of a topic with managed storage stops the
  VM before it removes the snapshot. Interrupted between the two, it leaves a stopped VM and its
  snapshot, which `vm.Reconciliation` reports as archived without a mark or fence check. For a
  deleted topic, the removal of the hub's row, the forget errand and the node's startup reap of
  unclaimed sandboxes keep it from being offered back. For an interrupted Destroy & recreate, the
  pending Recreate at the new generation, the node's refusal of the generation mismatch and the
  cleanup proof a Recreate needs keep it from being offered back.
- The hub's `stopped` evidence means a prepared record and no running VM, whether the disk is a
  snapshot, a stopped VM or both. Hubd applies a reconnect report's evidence even when the report
  also carries the last operation's cleanup proof, already checked when that operation completed, or
  a storage observation older than the periodic samples; both used to reject the whole report.
- macOS: launchd sends SIGTERM to the node and kills it after the job's exit timeout, 20 seconds by
  default. The Homebrew formula sets `stop_timeout 30` (launchd's `ExitTimeOut`), which `brew
  services stop` and `restart` honor. The stop budget is 8 seconds there, so the stops, the 5-second
  report wait and the API server's 5-second shutdown grace (18 seconds) also fit the 20-second
  default where launchd applies it regardless of the plist; whether it does at logout or shutdown is
  not tested. A Mac guest that needs more than 8 seconds is left running and killed, and comes back
  Stopped at the next start. What launchd does with a VM still stopping when it kills the node is
  not tested.
- The first upgrade to a node with this change is stopped by the old node, which detaches its VMs;
  systemd then kills them under the new unit. Operators stop their topics before that upgrade.
