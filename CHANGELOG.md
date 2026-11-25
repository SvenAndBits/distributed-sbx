# Changelog

## 1.0.0 (2026-11-25)

### Breaking Changes

#### First release of distributed-sbx

distributed-sbx runs isolated Linux microVM sandboxes, called topics, on the operator's machines and manages them from one desktop app.

- **Topics:** created on a node, with a project (a repository the sandbox clones) or without one. Each topic is its own microVM, configured by `.distributed/sandbox.yaml` in the checkout, by project configuration saved in the hub, or both. Topics support Stop, Start, Restart, Destroy & recreate, Archive and Delete.
- **Images:** the default sandbox image includes Claude Code and OpenCode; a project can select another image or have the node build one from its Dockerfile.
- **Terminals:** shell terminals on a topic. Claude Code and OpenCode sign-ins are brokered into the guest without the token values entering it.
- **Managed Docker:** a Docker engine inside the sandbox with retained volumes.
- **Vault:** short-lived Google Cloud credentials for the profiles the project declares.
- **Fleet:** SSH from the sandbox to shared machines, with keys held by hubd and per-machine approval.
- **Hub MCP server:** agents in the sandbox call hub API tools, each set to allow, approval or off.
- **Files and network:** a file browser with previews, a relay that serves web apps inside the sandbox on separate origins, browser launch requests from the guest, and a network policy that denies egress unless the project allows the host, with denials shown in the app.
- **Doctor:** `distributed-doctor` installs, checks, repairs and updates the hub, node and app.
- **Platforms:** hubd on Linux and macOS; the node on Linux with KVM (amd64, arm64) and Apple Silicon Macs; the desktop app as a macOS `.dmg` (Apple Silicon) and a Linux amd64 `.deb`. Mac components require macOS 26 or later.
- **Distribution:** private GitHub releases with `.deb` packages, tarballs and `SHA256SUMS`, the hubd and sandbox images on `ghcr.io`, and a private Homebrew tap.

## 0.0.0 (2026-11-24)
