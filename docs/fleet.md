# Fleet SSH access

Fleet gives a topic access to operator-managed SSH machines. Connections use the machine's existing
OpenSSH server, not an SSH gateway. The executing node relays authentication requests to hubd; the
SSH connection goes directly from the topic's sandbox to the target.

## Add a machine

1. Configure a remote account on the target. Both the client and server must support OpenSSH 8.9 or
   newer with host-bound public-key authentication. Existing Git SSH retains its separate OpenSSH
   9.9 requirement.
2. Open **Fleet** in the Hub and add a machine. Enter its name, direct DNS name or IP address, port
   and remote account. In **SSH key**, choose **Create** to generate an Ed25519 key in hubd,
   **Import** to supply a dedicated private key by file or paste (with its passphrase if needed), or
   **Existing** to reuse a saved Fleet key. **Create key** and **Import key** save the key
   separately from the machine. A file fills the same private-key input as paste; you do not need
   both.
3. Use **Copy public key** and install that line in the remote account's `~/.ssh/authorized_keys`
   through a trusted console or existing administration connection. Fleet does not provision the
   machine, install the key or test connectivity for you.
4. Obtain the target's raw host public key through a trusted channel, such as its console or your
   existing verified administration connection. For example, read
   `/etc/ssh/ssh_host_ed25519_key.pub` on the target. A network scan alone does not verify
   ownership.
5. Paste the verified host public key in **SSH host key**, select the nodes permitted to execute
   connections and choose **Add machine**. The host key identifies the server; it is not the login
   public key copied in step 3, a SHA256 fingerprint, or a full known_hosts row.

Read the host public key on the target through a trusted console:

```sh
cat /etc/ssh/ssh_host_ed25519_key.pub
```

Alternatively, scan from your computer, replacing the host and port in this example:

```sh
ssh-keyscan -p 22 -t ed25519 example.com | awk '{print $2 " " $3}'
```

A scan discovers a key but does not authenticate the server. Compare the result with a trusted
console or administrator before saving. The command removes the known_hosts hostname column so only
the public-key line remains.

Created and imported keys remain saved if you cancel the machine dialog or saving the machine fails.
Reopen the dialog and select the key under **Existing** instead of generating another key. If Fleet
cannot confirm a write, close the dialog and use **Retry** to reload the inventory before making
another change. A disconnected write may finish after that reload; a later stale-revision error
still requires closing, reopening and reviewing the latest inventory. Fleet never silently replays
the write.

Fleet credentials are encrypted in hubd. Their private material and import passphrases are not sent
to the node or sandbox. A credential cannot also belong to the unrestricted global SSH collection;
use a separate credential rather than sharing that identity.

Each machine has one endpoint and account. IPv4 and IPv6 literals are supported; CIDRs, proxy hops
and interface-scoped IPv6 are not. Ensure the topic's sandbox can resolve and reach the endpoint on
its configured port. Fleet listing is not a connectivity test.

Open a machine card to view its connection details and linked nodes. **Edit** changes its settings,
including comma-separated aliases and a one-line description. Aliases are unique across machine
names and aliases, ignoring case; they do not create SSH host names. The card's menu also offers
**Edit** and **Remove**. In the editor, put aliases containing commas inside double quotes and
double any literal quote: `"east, staging", "the ""builder"""`.

Agents can edit aliases and description through `label_fleet_machine`, using the revision returned
by `get_topic_fleet`. The tool changes no SSH settings and keeps permits and pending requests. It
can label machines not shared with the caller's topic. A label edit advances the Fleet revision: an
operator editor opened before the edit answers “Fleet changed; refresh before saving” and must be
reopened against the latest inventory.

## Manage SSH keys

Open **Settings → SSH keys** to browse the **Fleet** card. It lists each saved key's label,
algorithm, fingerprint and every referencing machine, including offline and unshared machines. The
row menu offers **View public key** and **Copy public key**. Public-key details include the creation
time and referencing machines; private material is never returned to the browser.

Choose **Create SSH key** to generate an Ed25519 key in hubd, or **Import SSH key** to supply a
dedicated OpenSSH private key by file or paste, with its passphrase if encrypted. These actions save
the key without creating a machine. View or copy its public key from the row menu, install it on the
target through trusted access, then select it under **Existing** in the Fleet machine editor.
Canceling that machine draft does not delete the key. Import inputs are cleared when saved or
dismissed; generated private keys never enter the browser.

Choose **Rename** from any key's row menu to change its label, including while machines use it. The
credential identity, creation time, machine references and existing approvals remain unchanged;
topics need no restart. To rotate key material, create or import a replacement, install its public
key on the target and reassign the machines before deleting the unused old key.

Choose **Delete key** from an unused key's row menu and confirm the key with **0 machines**. Cancel
keeps the key. Every configured machine blocks deletion, including offline and unshared machines;
their names appear in the row. Remove or reassign those machines first. A concurrent assignment
invalidates an open confirmation: close it to review the refreshed references. Deletion removes the
saved credential only; it does not terminate established SSH connections or remove remote
`authorized_keys` entries.

Validation failures leave the form editable. A stale-revision refusal requires closing and reopening
the form against the latest inventory. If a write cannot be confirmed, close all Fleet dialogs in
Settings and choose **Reload Fleet**. A successful explicit reload permits new changes; background
polls do not unlock writes, and no draft is automatically replayed.

The separate **SSH keys and signing** section configures sandbox Git authentication and signing, not
Fleet access. Create and import also remain available in the Fleet machine editor. See the
[credential identity decision](idl/0018-rename-fleet-credentials-without-replacing-their-identities.md).

Inventory recovery belongs to each screen's mounted Fleet inventory instance, not a shared or
durable lock. Navigating away unmounts it. Server revision checks remain authoritative if a write
finishes after a reload or navigation.

## Share with a topic

Choose machine names in **Integrations → Fleet** when creating a topic. Selected machines begin with
**Require approval**. Unselected machines remain denied.

An existing topic's Fleet controls offer **Deny**, **Require approval** and **Always allow**. These
are topic shares, not machine policies. A share does not authorize an ineligible node. A changed
egress rule may require an explicit **Restart**; Fleet never interrupts work automatically. Public
configuration and shares otherwise refresh without restarting anything in the sandbox.

## Connect

Run `distributed-fleet list` in a topic terminal to obtain the current configuration path, machine
names, comma-separated aliases, SSH accounts and stable SSH targets. A machine's description appears
beneath its row when present. `distributed-fleet list --json` includes each machine's id, aliases
and description alongside its name, account and target. The list does not include access policies or
approval status. Use the returned path and target:

```sh
ssh -F /path/from/list/ssh_config fleet-machine-id
scp -F /path/from/list/ssh_config ./report.txt fleet-machine-id:/tmp/report.txt
sftp -F /path/from/list/ssh_config fleet-machine-id
```

The paths and aliases above are examples; copy the actual values from discovery. Fleet does not edit
your `~/.ssh/config` and does not provide an SSH launcher. Its separate configuration pins the host
key and excludes ambient identities, proxies and agent forwarding.

Claude Code in the topic is told to run `distributed-fleet list` and to use `ssh -F` with its result
([Agent instructions](sandboxing.md#agent-instructions)). OpenCode is not told.

## Approvals

When a shared machine requires approval, open **Pending connections** above the topic's tabs, on the
topic's Fleet card, or on the Fleet page. While the request is pending, the topic's sidebar row
shows a waiting dot and a tinted name ("Approval pending"); stopped rows stay unmarked. **Later**
keeps the request pending.

Choose:

- **Once**: one signature issuance. A lost response or failed login does not refund it.
- **15 minutes**: new signatures for this topic and machine until 15 minutes after the decision.
- **Topic**: new signatures for this topic and machine until the permit is cleared.
- **Deny**: refuse this attempt without changing the share.

Requests expire after 90 seconds by default. Set hubd's `DISTRIBUTED_FLEET_APPROVAL_LIFETIME` or
`serve --fleet-approval-lifetime` to a positive Go duration at most `90s` to shorten this window.
The node waits up to 100 seconds for hubd's response. The target's `LoginGraceTime` may expire
earlier; retry ordinary SSH if the connection times out. Each new attempt requires fresh
authentication; signing responses are not stored or replayed. If hubd is unavailable, no new
signatures can be issued.

Permits and pending requests clear on topic lifecycle changes except Stop. Shares persist until
topic deletion. Editing a machine's name, endpoint, port, account, credential, host key or eligible
nodes clears its permits and pending requests. Edits only to aliases or description keep both;
changing a share clears its permits. A Deny share overrides permits. Removing a machine removes its
shares and public configuration.

Permit expiry or withdrawal does not terminate authenticated SSH connections, multiplexed channels
or detached remote jobs. Signature issuance is not proof that a login succeeded.

## Rotate host trust or credentials

Verify a replacement host key through a trusted channel before editing the machine. Create or import
a replacement Fleet credential, install its public key on the remote account and select it on the
machine. Update the target's `authorized_keys` when retiring the old credential. Machine edits
cancel existing approval state; established SSH connections remain subject to ordinary SSH rules.

## Trust boundaries

The owning node is trusted, and everything in a topic's sandbox shares the topic's authority. Fleet
governs its own credentials, not unrelated host keys or every network route. Every process in the
sandbox can use the topic's shares.

Host-bound authentication verifies the host key and account, not the DNS name or IP address.
Machines sharing the same host key, account and Fleet credential cannot be distinguished
cryptographically. Use distinct identities when that distinction must be enforced.

Machine and share changes reach running processes through live discovery; sandbox network changes
require an explicit Restart when marked.
