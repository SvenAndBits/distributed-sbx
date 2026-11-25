//go:build sandboxvm

// fakeRuntime is the manager's vmRuntime without a hypervisor: sandboxes and
// snapshot groups as entries in two maps, each disk an opaque identity, and every
// call written to a ledger in the order it arrived. The data-safety tests in
// manager_fake_test.go assert on that ledger — which call came before which,
// and which never came — rather than on anything inside a guest.
//
// What it models of msb, the runtime the node really runs on:
//
//   - A create boots detached and running. A name the runtime already holds,
//     in any state, is refused (ErrSandboxAlreadyExists); a create from a
//     snapshot that is not there is refused (ErrSnapshotNotFound).
//   - A disk is a copy, never a reference. A boot from the image gets a fresh
//     disk; a boot from a snapshot, and a snapshot of a sandbox, copy the
//     disk they came from — so removing a snapshot under a VM booted from it
//     costs that VM nothing, as in msb.
//   - A snapshot needs its sandbox stopped (ErrSnapshotSandboxRunning) and is
//     an immutable member of a group, the source sandbox's name unless named.
//     A forced create is refused. The capture becomes the head when the group
//     had none, or when the sandbox booted from the current head; otherwise
//     the head stays until selected (`group:member`). A bare group name means
//     its head, and a group without one is not found. The head cannot be
//     removed while other members remain. Removing a sandbox needs it stopped
//     (ErrSandboxStillRunning). Lookups and removals of names that are not
//     there answer the not-found kinds the manager tests for with IsKind.
//   - A handle from GetSandbox or a listing carries the status as it was at
//     the lookup, like the SDK's; its Stop and Kill act on the sandbox now.
//   - An attached connection stops its VM, and once closed or detached it is
//     spent: using it again is an error, as a released SDK handle is.
//   - reboot is a host reboot: every running VM stops, its definition and
//     disk stay, and every live connection is spent.
//
// What it does not model: a guest. Nothing execs, there are no logs, no
// network and no filesystem, so Manager.Sandbox refuses a fake VM and the deny
// reader cannot run (no test sets a deny handler with a callback). Managed
// storage is not modelled either — no ext4, no disk custody store, no
// readiness contract — so the tests use unmanaged configs, and the one that
// passes a managed config asserts only what happens before the boot. Nor are
// timing, crash, draining or paused states, handle-held replacement refusals,
// snapshot indexes and child snapshots, or labels beyond carrying them.
package vm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// fakeCall is one ledger entry: the call and the sandbox or snapshot it named.
type fakeCall struct {
	op, name string
}

func (c fakeCall) String() string { return c.op + " " + c.name }

type fakeVM struct {
	status microsandbox.SandboxStatus
	disk   string
	labels map[string]string
	conn   *fakeSandbox
	// parent is the snapshot ID the VM booted from, empty for an image boot.
	parent string
	// logDir is the log directory the create named; the runtime links the
	// sandbox's logs to it.
	logDir string
}

type fakeSnapshot struct {
	disk   string
	labels map[string]string
}

// fakeGroup is a snapshot group: its members by ID, and the head's ID.
type fakeGroup struct {
	head    string
	members map[string]fakeSnapshot
}

type fakeRuntime struct {
	mu        sync.Mutex
	sandboxes map[string]*fakeVM
	groups    map[string]*fakeGroup
	disks     int
	snaps     int
	calls     []fakeCall
	// faults fails the next call to an op with its error, once.
	faults map[string]error
	// modified is every Modify an attached connection took, in order.
	modified []microsandbox.ModifyOptions
	// enter, when set, is called at the start of every call, outside the
	// lock, so a test can hold one call open while it does something else.
	enter func(fakeCall)
}

func (f *fakeRuntime) ImageDigest(context.Context, string) (string, error) {
	return "", errors.New("fake runtime has no cached image")
}

func (f *fakeRuntime) GoldenGuest(attachedSandbox) (goldenGuest, error) {
	return nil, errors.New("fake runtime has no guest")
}
func (f *fakeRuntime) RemoveImage(context.Context, string, bool) error { return nil }

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{
		sandboxes: map[string]*fakeVM{},
		groups:    map[string]*fakeGroup{},
		faults:    map[string]error{},
	}
}

// record enters a call into the ledger and answers its injected fault, if
// any. The lock is held on return; the caller releases it.
func (f *fakeRuntime) record(op, name string) error {
	call := fakeCall{op, name}
	if f.enter != nil {
		f.enter(call)
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	if err, ok := f.faults[op]; ok {
		delete(f.faults, op)
		return err
	}
	return nil
}

// fail makes the next call to op fail with err.
func (f *fakeRuntime) fail(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults[op] = err
}

// ledger is every call so far, as "op name" lines.
func (f *fakeRuntime) ledger() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	lines := make([]string, len(f.calls))
	for i, call := range f.calls {
		lines[i] = call.String()
	}
	return lines
}

// reboot stops every running VM and spends every connection.
func (f *fakeRuntime) reboot() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, vm := range f.sandboxes {
		if vm.status == microsandbox.SandboxStatusRunning {
			vm.status = microsandbox.SandboxStatusStopped
		}
		if vm.conn != nil {
			vm.conn.spent = true
			vm.conn = nil
		}
	}
}

// seed puts a sandbox on the machine the way something before this manager
// left it, and answers its disk.
func (f *fakeRuntime) seed(name string, status microsandbox.SandboxStatus) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	disk := f.freshDisk()
	f.sandboxes[name] = &fakeVM{status: status, disk: disk}
	return disk
}

// diskOf is the disk a sandbox runs on, empty for none.
func (f *fakeRuntime) diskOf(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if vm, ok := f.sandboxes[name]; ok {
		return vm.disk
	}
	return ""
}

// snapshotDisk is the disk a snapshot group's head holds, empty for none.
func (f *fakeRuntime) snapshotDisk(group string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	snapshot, _, err := f.resolve(group)
	if err != nil {
		return ""
	}
	return snapshot.disk
}

// members is how many snapshots a group holds.
func (f *fakeRuntime) members(group string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[group]; ok {
		return len(g.members)
	}
	return 0
}

// resolve answers the snapshot a reference names — a bare group's head, or a
// `group:member` — and its ID. Called with the lock held.
func (f *fakeRuntime) resolve(ref string) (fakeSnapshot, string, error) {
	group, member, qualified := strings.Cut(ref, ":")
	g, ok := f.groups[group]
	if !ok {
		return fakeSnapshot{}, "", notFound(microsandbox.ErrSnapshotNotFound, ref)
	}
	if !qualified {
		member = g.head
	}
	snapshot, ok := g.members[member]
	if !ok {
		return fakeSnapshot{}, "", notFound(microsandbox.ErrSnapshotNotFound, ref)
	}
	return snapshot, member, nil
}

func (f *fakeRuntime) freshDisk() string {
	f.disks++
	return fmt.Sprintf("disk-%d", f.disks)
}

func notFound(kind microsandbox.ErrorKind, name string) error {
	return &microsandbox.Error{Kind: kind, Message: "not found: " + name}
}

func (f *fakeRuntime) CreateSandbox(_ context.Context, name string, opts ...microsandbox.SandboxOption) (attachedSandbox, error) {
	var config microsandbox.SandboxConfig
	for _, opt := range opts {
		opt(&config)
	}
	if err := f.record("CreateSandbox", name); err != nil {
		f.mu.Unlock()
		return nil, err
	}
	defer f.mu.Unlock()
	if _, taken := f.sandboxes[name]; taken {
		return nil, &microsandbox.Error{Kind: microsandbox.ErrSandboxAlreadyExists, Message: "sandbox already exists: " + name}
	}
	disk, parent := "", ""
	if config.FromSnapshot != "" {
		snapshot, id, err := f.resolve(config.FromSnapshot)
		if err != nil {
			return nil, err
		}
		disk, parent = snapshot.disk, id
	} else {
		disk = f.freshDisk()
	}
	conn := &fakeSandbox{runtime: f, name: name}
	vm := &fakeVM{status: microsandbox.SandboxStatusRunning, disk: disk, labels: config.Labels, conn: conn, parent: parent, logDir: config.LogDir}
	f.sandboxes[name] = vm
	return conn, nil
}

func (f *fakeRuntime) GetSandbox(_ context.Context, name string) (sandboxHandle, error) {
	err := f.record("GetSandbox", name)
	defer f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	vm, ok := f.sandboxes[name]
	if !ok {
		return nil, notFound(microsandbox.ErrSandboxNotFound, name)
	}
	return f.handle(name, vm), nil
}

func (f *fakeRuntime) handle(name string, vm *fakeVM) *fakeHandle {
	config, _ := json.Marshal(struct {
		Labels map[string]string `json:"labels"`
	}{vm.labels})
	return &fakeHandle{runtime: f, name: name, status: vm.status, config: string(config)}
}

func (f *fakeRuntime) RemoveSandbox(_ context.Context, name string) error {
	err := f.record("RemoveSandbox", name)
	defer f.mu.Unlock()
	if err != nil {
		return err
	}
	vm, ok := f.sandboxes[name]
	if !ok {
		return notFound(microsandbox.ErrSandboxNotFound, name)
	}
	if vm.status == microsandbox.SandboxStatusRunning {
		return &microsandbox.Error{Kind: microsandbox.ErrSandboxStillRunning, Message: "sandbox still running: " + name}
	}
	delete(f.sandboxes, name)
	return nil
}

func (f *fakeRuntime) ListSandboxes(context.Context) ([]sandboxHandle, error) {
	err := f.record("ListSandboxes", "")
	defer f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	all := make([]sandboxHandle, 0, len(f.sandboxes))
	for name, vm := range f.sandboxes {
		all = append(all, f.handle(name, vm))
	}
	return all, nil
}

func (f *fakeRuntime) SnapshotCreate(_ context.Context, opts microsandbox.SnapshotCreateOptions) (snapshotCapture, error) {
	err := f.record("Snapshot.Create", opts.FromSandbox)
	defer f.mu.Unlock()
	if err != nil {
		return snapshotCapture{}, err
	}
	if opts.Force {
		return snapshotCapture{}, &microsandbox.Error{Kind: microsandbox.ErrInvalidConfig, Message: "grouped snapshots are immutable"}
	}
	vm, ok := f.sandboxes[opts.FromSandbox]
	if !ok {
		return snapshotCapture{}, notFound(microsandbox.ErrSandboxNotFound, opts.FromSandbox)
	}
	if vm.status == microsandbox.SandboxStatusRunning {
		return snapshotCapture{}, &microsandbox.Error{Kind: microsandbox.ErrSnapshotSandboxRunning, Message: "sandbox is running: " + opts.FromSandbox}
	}
	name := cmp.Or(opts.Group, opts.FromSandbox)
	g, ok := f.groups[name]
	if !ok {
		g = &fakeGroup{members: map[string]fakeSnapshot{}}
		f.groups[name] = g
	}
	f.snaps++
	id := fmt.Sprintf("snap-%d", f.snaps)
	g.members[id] = fakeSnapshot{disk: vm.disk, labels: opts.Labels}
	changed := g.head == "" || g.head == vm.parent
	if changed {
		g.head = id
	}
	return snapshotCapture{ID: id, HeadChanged: changed}, nil
}

func (f *fakeRuntime) SnapshotOpen(_ context.Context, ref string) (snapshotArtifact, error) {
	err := f.record("Snapshot.Open", ref)
	defer f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	snapshot, _, err := f.resolve(ref)
	if err != nil {
		return nil, err
	}
	return fakeArtifact{snapshot.labels}, nil
}

func (f *fakeRuntime) SnapshotList(context.Context) ([]snapshotHandle, error) {
	err := f.record("Snapshot.List", "")
	defer f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var all []snapshotHandle
	for name, g := range f.groups {
		for id := range g.members {
			all = append(all, fakeSnapshotHandle{id: id, group: name})
		}
	}
	return all, nil
}

func (f *fakeRuntime) SnapshotHead(_ context.Context, selector string) (string, error) {
	err := f.record("Snapshot.Head", selector)
	defer f.mu.Unlock()
	if err != nil {
		return "", err
	}
	_, id, err := f.resolve(selector)
	if err != nil {
		return "", err
	}
	if group, _, selects := strings.Cut(selector, ":"); selects {
		f.groups[group].head = id
	}
	return id, nil
}

func (f *fakeRuntime) SnapshotRemove(_ context.Context, ref string) error {
	// Ledgered by group: a member's ID is the fake's own counter, and what a
	// test orders is which topic's snapshot went before which other call.
	group, member, qualified := strings.Cut(ref, ":")
	err := f.record("Snapshot.Remove", group)
	defer f.mu.Unlock()
	if err != nil {
		return err
	}
	g, ok := f.groups[group]
	if !qualified || !ok {
		return notFound(microsandbox.ErrSnapshotNotFound, ref)
	}
	if _, ok := g.members[member]; !ok {
		return notFound(microsandbox.ErrSnapshotNotFound, ref)
	}
	if member == g.head && len(g.members) > 1 {
		return &microsandbox.Error{Kind: microsandbox.ErrInvalidConfig, Message: "the head of a group with other members: " + ref}
	}
	delete(g.members, member)
	if member == g.head {
		// The emptied group stays, as the runtime's directory does.
		g.head = ""
	}
	return nil
}

// stopVM stops a sandbox by name, as a handle's or a connection's Stop does.
// Called with the lock held.
func (f *fakeRuntime) stopVM(name string) error {
	vm, ok := f.sandboxes[name]
	if !ok {
		return notFound(microsandbox.ErrSandboxNotFound, name)
	}
	vm.status = microsandbox.SandboxStatusStopped
	return nil
}

// fakeSandbox is an attached connection to a fake VM.
type fakeSandbox struct {
	runtime *fakeRuntime
	name    string
	// spent is a connection closed, detached, or lost to a reboot. Guarded
	// by the runtime's lock.
	spent bool
}

func (s *fakeSandbox) Name() string { return s.name }

func (s *fakeSandbox) use(op string) error {
	if err := s.runtime.record(op, s.name); err != nil {
		return err
	}
	if s.spent {
		return fmt.Errorf("the connection to %s is released", s.name)
	}
	return nil
}

// requireStopBound fails a stop the manager did not bound: the runtime waits on
// a guest for as long as it takes, so an unbounded stop can hang a lifecycle
// operation on a guest that never powers off.
func requireStopBound(ctx context.Context) error {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > vmStopTimeout {
		return errors.New("the fake runtime refuses a stop without the manager's bound")
	}
	return nil
}

func (s *fakeSandbox) Stop(ctx context.Context, _ ...microsandbox.StopOption) error {
	if err := requireStopBound(ctx); err != nil {
		return err
	}
	err := s.use("Stop")
	defer s.runtime.mu.Unlock()
	if err != nil {
		return err
	}
	return s.runtime.stopVM(s.name)
}

func (s *fakeSandbox) release(op string) error {
	err := s.use(op)
	defer s.runtime.mu.Unlock()
	if err != nil {
		return err
	}
	s.spent = true
	if vm, ok := s.runtime.sandboxes[s.name]; ok && vm.conn == s {
		vm.conn = nil
	}
	return nil
}

func (s *fakeSandbox) Close() error { return s.release("Close") }

func (s *fakeSandbox) Detach(context.Context) error { return s.release("Detach") }

func (s *fakeSandbox) LogStream(context.Context, microsandbox.LogStreamOptions) (*microsandbox.LogStreamHandle, error) {
	err := s.use("LogStream")
	defer s.runtime.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("the fake runtime keeps no logs for %s", s.name)
}

func (s *fakeSandbox) Modify(_ context.Context, opts microsandbox.ModifyOptions) (*microsandbox.SandboxModificationPlan, error) {
	err := s.use("Modify")
	defer s.runtime.mu.Unlock()
	if err != nil {
		return nil, err
	}
	s.runtime.modified = append(s.runtime.modified, opts)
	return &microsandbox.SandboxModificationPlan{Sandbox: s.name, Status: string(microsandbox.SandboxStatusRunning), Applied: true, Policy: opts.Policy}, nil
}

// fakeHandle is a looked-up sandbox: its status as of the lookup.
type fakeHandle struct {
	runtime *fakeRuntime
	name    string
	status  microsandbox.SandboxStatus
	config  string
}

func (h *fakeHandle) Name() string                       { return h.name }
func (h *fakeHandle) Status() microsandbox.SandboxStatus { return h.status }
func (h *fakeHandle) ConfigJSON() string                 { return h.config }

func (h *fakeHandle) Stop(ctx context.Context, _ ...microsandbox.StopOption) error {
	if err := requireStopBound(ctx); err != nil {
		return err
	}
	err := h.runtime.record("handle.Stop", h.name)
	defer h.runtime.mu.Unlock()
	if err != nil {
		return err
	}
	return h.runtime.stopVM(h.name)
}

func (h *fakeHandle) Kill(context.Context, ...microsandbox.KillOption) error {
	err := h.runtime.record("handle.Kill", h.name)
	defer h.runtime.mu.Unlock()
	if err != nil {
		return err
	}
	return h.runtime.stopVM(h.name)
}

func (h *fakeHandle) Modify(_ context.Context, opts microsandbox.ModifyOptions) (*microsandbox.SandboxModificationPlan, error) {
	err := h.runtime.record("handle.Modify", h.name)
	defer h.runtime.mu.Unlock()
	if err != nil {
		return nil, err
	}
	vm, ok := h.runtime.sandboxes[h.name]
	if !ok {
		return nil, notFound(microsandbox.ErrSandboxNotFound, h.name)
	}
	if opts.Labels != nil {
		vm.labels = opts.Labels
	}
	return &microsandbox.SandboxModificationPlan{Sandbox: h.name, Status: string(vm.status), Applied: true, Policy: opts.Policy}, nil
}

func (h *fakeHandle) Connect(context.Context) (attachedSandbox, error) {
	err := h.runtime.record("handle.Connect", h.name)
	defer h.runtime.mu.Unlock()
	if err != nil {
		return nil, err
	}
	vm, ok := h.runtime.sandboxes[h.name]
	if !ok {
		return nil, notFound(microsandbox.ErrSandboxNotFound, h.name)
	}
	if vm.status != microsandbox.SandboxStatusRunning {
		return nil, fmt.Errorf("sandbox %s is %s, not running", h.name, vm.status)
	}
	conn := &fakeSandbox{runtime: h.runtime, name: h.name}
	vm.conn = conn
	return conn, nil
}

type fakeSnapshotHandle struct{ id, group string }

func (h fakeSnapshotHandle) ID() string     { return h.id }
func (h fakeSnapshotHandle) Group() *string { return &h.group }

type fakeArtifact struct{ labels map[string]string }

func (a fakeArtifact) Labels() map[string]string { return a.labels }

// callsOf filters a ledger to the lines naming one op.
func callsOf(ledger []string, op string) []string {
	var found []string
	for _, line := range ledger {
		if strings.HasPrefix(line, op+" ") {
			found = append(found, line)
		}
	}
	return found
}
