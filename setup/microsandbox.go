package setup

// The fork microsandbox runtime a sandbox-capable node boots topics with, and
// the one place its commit is pinned.
//
// The node runs its topics inside microVMs with a *fork* of microsandbox — the
// fork carries changes that are ours on top of upstream (network-policy denial
// events and their log, broker-backed OAuth secrets, agentd exec lifecycle
// fixes, and the release workflow that builds this runtime), so a node cannot
// use the stock runtime off a registry.
//
// Nothing builds that runtime here. The fork publishes it as a release
// (`MicrosandboxRuntimeTag`), one tarball per platform; `packaging/runtime-fetch.sh`
// downloads the tarball, checks it against `packaging/runtime.sha256` and
// verifies it, the node's package carries it, and the node finds it at the
// packaged path (`runtime_locate.go`): an installed package sandboxes a topic
// with nothing having been run on the machine. A checkout fetches the same tree
// with `make runtime`.
//
// `packaging/runtime-fetch.sh` and `packaging/runtime-verify.sh` read the pin
// out of this file by name, so the file and the two constants keep their
// names.

// The fork release whose runtime a sandbox-capable node boots through. The
// runtime's FFI must agree with the FFI the node daemon loads, and both come
// from this release — the msb binary and libkrunfw, and the Go FFI cdylib the
// node loads through MICROSANDBOX_FFI_PATH.
//
// The microsandbox Go SDK module is replaced with the fork's module at this tag
// in go.mod (`TestGoModReplacesTheSDKWithTheRuntimeTag`). The fork's FFI reaches
// the node through the SDK's `microsandbox_ffi_path` build tag, pointed at the
// cdylib the release carries.
const (
	// MicrosandboxRuntimeTag is the fork release the runtime tarballs are
	// downloaded from, and the version the go.mod replacement names.
	MicrosandboxRuntimeTag = "v0.7.13-gitii.7"

	// MicrosandboxForkRef is the fork commit that release was built from, as
	// its `distributed-runtime.commit` records it, so the msb binary the node
	// spawns and the FFI it loads share an ABI. Bumping the release moves this,
	// the go.mod replacement and `packaging/runtime.sha256` together.
	MicrosandboxForkRef = "b4df786080adc0083526c3eeef39c5e3d371190f"
)
