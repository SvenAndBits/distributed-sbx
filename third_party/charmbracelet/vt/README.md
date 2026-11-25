# Local x/vt module

This is `github.com/charmbracelet/x/vt` at `vt/v0.1.0`, commit
`43427fdbad12fde220b737fc36303291a5ce4602` of
[charmbracelet/x](https://github.com/charmbracelet/x/tree/43427fdbad12fde220b737fc36303291a5ce4602/vt).
The upstream `vt/` tree is `ce4a436ce95b6297c23865b5d8e98fc77701d12a`.
The root `go.mod` names that release and replaces it with this module. Its Go
toolchain and dependencies are maintained independently of upstream's manifest.

`answers.go` adds the replies upstream leaves out and narrows the one it
overstates. This emulator is the only terminal that answers a topic terminal's
queries — the hub draws a copy of its screen and deliberately answers nothing — so a question it does not
answer is a program waiting for a reply that never comes, and a capability it
claims is one the operator's window has to deliver.

- OSC 4 and OSC 104, a palette entry and its reset.
- DECRQSS, for the five settings xterm.js answers.
- The multi-value forms of OSC 10, 11 and 12, which `osc.go` used to read as
  invalid and drop.
- Primary device attributes without 132 columns or selective erase: DECCOLM is
  not implemented here, DECSCA is stubbed out, and xterm.js claims neither.
- `SetDefaultCursorStyle`, and in `emulator.go` a default palette and a default
  cursor behind the current ones, so a program that resets an entry — or the
  whole terminal, through `esc.go` — gets what this terminal was built with
  rather than the library's.

The device attributes handler upstream registered in `handlers.go` is gone: the
reply lives in `answers.go`, where what this terminal claims about itself is
decided, and two handlers writing two different answers is worse than one.

`reflow.go` adds normal-screen resize reflow inside the emulator, where the
parser, both screen buffers, cursor, and pending-wrap state can be preserved.
The accompanying changes in `emulator.go` and `csi_mode.go` retain pending-wrap
state while the other screen is active. `screen.go` also clears scrollback on
reset. Upstream does not provide these behaviors or the answering patches above;
the root replacement supplies them for both host and sandbox PTYs.
