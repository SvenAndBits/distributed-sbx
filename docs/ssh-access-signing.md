# Sandbox SSH access and commit signing

The configured Git identity applies to every topic's sandbox. Every sandbox receives the hub-wide
key collection at creation or restart; there is no per-topic key selection. Private keys remain
encrypted in hubd and never reach the node or guest.

## Import and register keys

1. Open **Settings → SSH keys and signing → Import SSH key**. Enter a **Label**, choose the key file
   or paste one **OpenSSH private key**, and supply its **Passphrase** if encrypted. Choose
   **Import**.
2. From the key's **⋯**, use **Copy public key** and register it manually in your GitHub account's
   **SSH and GPG keys** settings. Choose **Authentication Key** for repository access and **Signing
   Key** for commit verification. To use the same key for both, register it separately for both
   purposes.
3. Each key's row states its GitHub registration across connected accounts, for authentication and
   signing independently: **registered** if any account has the key, **not registered** if all
   account lookups succeeded without finding it, or **unknown** if a lookup was unavailable and none
   matched. The facts are read back with every change; a change is the way to ask again.

Supported private keys are Ed25519, RSA with SHA-2 signatures, and ECDSA. Hardware-key references,
certificates, unsupported types, duplicate public identities, malformed keys and wrong passphrases
are rejected. The import passphrase is discarded after parsing; usable private material is sealed
under hubd's encryption key. Reads expose only public metadata and the public key. Importing never
selects a default or registers anything on GitHub.

Registration is not proof of repository access or a Verified commit. Authentication permissions
remain GitHub's; commit verification also depends on the signing registration and committer email.

## Choose authentication and signing independently

The choices sit on the section and save as they are made:

- **GitHub authentication key** pins the selected public identity for `github.com` with
  `IdentitiesOnly=yes`. **Agent discovery** installs no managed identity pin: normal OpenSSH
  discovery may offer any available agent key, including one selected only for signing. Clearing
  this selection is not revocation.
- **Commit signing key** enables automatic SSH commit signing when selected. Set an explicit
  **Committer** name and email first, from the Committer row's **Edit**; a signing key cannot be
  chosen without one. The email must be verified on the GitHub account that registers the signing
  key to obtain GitHub verification. distributed-sbx does not infer either field from a key comment
  or verify the email itself. If GitHub blocks command-line pushes that expose a private email, use
  the noreply address shown in your GitHub email settings. Keep the account's privacy protection
  enabled.
- **Unsigned** disables managed automatic signing and retains the configured identity. An empty
  collection or no selected signer never blocks preparation or ordinary unsigned commits. Once
  signing is selected, a signing failure fails the commit; distributed-sbx does not retry unsigned.

The **Committer** name and email also apply to unsigned commits. Either field may be set
independently while unsigned. The managed Git configuration in the guest sets `user.name` and
`user.email` from the configured fields; an unset field keeps the image user's own Git
configuration. These fields do not enable signing or authenticate GitHub access.

Setup and terminals use the applied snapshot: restart the sandbox to apply edits.

Authentication and signing may use the same key or different keys. All snapshot keys remain
available to code in the VM regardless of these defaults. For another identity, use standard SSH
configuration or an explicit public-key file with `ssh -i /etc/distributed-ssh/<key-id>.pub -o
IdentitiesOnly=yes`. Managed public files live in `/etc/distributed-ssh/`; the agent socket is
`/run/distributed-ssh/agent.sock`.

The managed Git include covers setup, additional clones, linked worktrees and terminals. It sets
`gpg.format=ssh`, `user.signingkey` and `commit.gpgsign`, and supplies an `allowed_signers` file for
local verification with `git log --show-signature`. That file verifies commit identities;
`known_hosts` verifies SSH servers. Explicit Git configuration can override automatic signing.
Require signed commits with repository rules if enforcement is needed.

## Network access and server trust

For a linked GitHub project, preparation captures the provider's SSH clone URL, including its host,
user and port. GitHub Enterprise uses its returned endpoint, not `github.com`. The selected managed
authentication key applies to that host. Source metadata and key selection do not authorize network
access: the SSH host and port require an explicit project network allow entry or operator approval.
A connected account or repository credential supplies initial source metadata. Removing credentials
does not clear a topic's retained binding. No API credential is included in the public source or SSH
configuration.

Repository SSH destinations and private module repositories require their own entry in the project's
`.distributed/sandbox.yaml` or an operator network approval:

```yaml
network:
  allow:
    - modules.example.com:2222
```

Importing or registering a key does not grant egress to other hosts. The node service user's CLI and
OpenSSH configuration and its configured Git protocol determine whether the node's project checkout
uses SSH or HTTPS. Existing checkout directories and remote URLs are not converted. The initial
sandbox clone uses HTTPS with its per-repository PAT; the public SSH endpoint is used for native SSH
operations. Private Terraform modules can use their normal Git SSH source URLs once SSH access and
network policy are configured; project images supply Terraform themselves.

GitHub's and GitLab.com's published host keys are bundled and listed as built in under **Trusted
hosts**. **Add host** adds another server without replacing the built-ins: **Scan** accepts a host
name or IP address (port 22), `host:port`, or `[IPv6]:port`. The hub lists the keys offered at that
endpoint with their fingerprints, and you tick the ones whose fingerprints match what the host's
owner publishes; **Paste** takes one validated `known_hosts` line obtained through an authenticated
source. A scan trusts whoever answered at that address, which is why the fingerprints are shown
before anything is added. The hub refuses to dial its own loopback and link-local addresses; private
network hosts are scanned like any other. An added host is removed from its row. Trust for a
nonstandard port uses `[host]:port` in `known_hosts` and does not trust the same host on other
ports. Scanning and adopting trust do not grant network access. Strict checking and batch mode
reject unknown or mismatched hosts rather than prompting for trust on first use. Trust edits apply
on sandbox restart. Published provider key changes ship as a hub update to
`sshkeys/github_known_hosts` or `sshkeys/gitlab_known_hosts` with a settings revision bump; restart
sandboxes to adopt that trust. Other endpoints and ports require their own trusted entries; the
bundled `gitlab.com` entry does not trust an alternate SSH host or port automatically.

## Applying changes and removing keys

Creation, Restart, Destroy & recreate, and restoration that boots a new VM capture the entire public
key collection, defaults, identity and trust when the operation is accepted. The first complete
preparation command also pins the provider's repository endpoints into that public snapshot. Retries
retain that snapshot. Endpoint changes apply on the next Restart, not on a new terminal or
reconnect. A new terminal, node/hub restart, or tunnel reconnect reuses the applied snapshot. The
topic's configuration-change indicator offers **Restart Sandbox…** when its SSH revision differs
from global Settings.

New imports wait for a sandbox restart. A selected key cannot be deleted: its row says **in use**
and **Delete key** stays disabled until both selections that reference it are cleared or replaced.
Deletion rejects subsequent agent requests immediately, even on already-open agent sockets.
Previously authorized requests may finish, and existing authenticated SSH connections are not
disconnected. Old sandbox configurations that pin a deleted key report authentication/signing
failures until restarted. Reimporting the same key creates a new ID and cannot revive an old
binding.

## Custody and availability

The guest helper exposes a keyless Unix agent socket. A node-initiated runtime TCP connection
carries agent list/sign requests to the node, which forwards them over its authenticated hub
connection; hubd alone decrypts keys and signs. Readiness is established before clone and setup.
Project env and guest `.envrc` results cannot replace the managed `SSH_AUTH_SOCK`.

All code in a VM can exercise all its available keys. Keeping private bytes out of the VM does not
limit what those keys authorize. Egress policy and host trust do not cryptographically bind agent
signatures to a destination. The node/hub connection is also a trust boundary: use WSS to encrypt
that hop; TLS-terminating proxies are trusted, and configured WS or plaintext proxy hops are not
encrypted. A hub outage produces bounded agent failures without disabling selected signing.

## Image requirements

Managed SSH requires **OpenSSH ≥9.9**, **Git ≥2.34** and `ssh-keygen` in the guest image. The
default image, based on Debian trixie-slim, includes `openssh-client`. The node's read-only
`/opt/distributed` support layer carries the static helper for Linux amd64 and arm64.

**Restart retains the guest filesystem and image**; an image change requires **Destroy & recreate**,
after preserving needed work. distributed-sbx and `distributed-doctor` do not install guest packages
or modify guest disks.
