# Hub startup configuration

Hubd keeps the accepted deployment configuration in its database. Flags, environment variables and
the service environment file describe desired configuration. Editing them does not migrate stored
state or replace certificates.

The tracked settings are the relay authority and scheme, public hub URL, allowed browser origins,
GitHub API/OAuth URLs and registry origin overrides. The GitHub OAuth client ID is taken from the
startup inputs at every start and is not pending on its own: nothing the hub keeps depends on which
app the device flow names, so registering an app after the first start, or changing it, takes effect
on the next restart. It stays with the accepted app while the GitHub API or web URL is pending,
since an app is registered at one GitHub. Listen addresses, logging, polling and node TTL remain
runtime settings. Database, data-directory, encryption-key and environment-file paths are bootstrap
inputs used to locate the installation.

`--data-dir` (`DISTRIBUTED_DATA_DIR`) is the directory that holds the encryption key files: the
wrapped key (`hub-dek.cred` on Linux, `hub-dek.wrapped` on macOS) and the recovery copy
`hub-dek.recovery.json`. It defaults to the directory of the database (`--db`, `DISTRIBUTED_DB`) and
must be an absolute path. `distributed-hubd setup`, `password` and `recover` accept the same flag.
The packaged system unit allows hubd to write only to `/var/lib/distributed-hubd`, so a packaged
system hub's data directory must be that directory unless the unit is given write access to another
one (`ReadWritePaths=`).

On a fresh installation, hubd records its validated initial configuration.

## Pending changes

When desired settings differ, hubd continues using its complete accepted deployment configuration.
It reports the mismatch at startup and beneath the hub's shared header on every screen. **Review
changes** shows the accepted values in use alongside the desired values. Closing that dialog does
not dismiss the condition. The notice disappears when a subsequent startup observes matching
configuration.

```sh
distributed-doctor check
distributed-doctor fix hubd.config.accepted
```

The doctor's finding is explicitly about the last recorded startup observation. When the service's
environment file contains the observed desired values, its repair restores the corresponding
accepted values and restarts hubd. It preserves unrelated settings and checks that neither the
recorded observation nor the file changed since planning the repair. Review the plan: this restores
the old configuration rather than applying the requested new one.

If flags, service overrides or newer file edits account for the mismatch, the doctor reports it
without inventing an automatic repair. Restore the accepted values in those inputs and restart hubd.
A migration to new deployment identities needs a setting-specific operation; there is no general
accept command that bypasses dependent state.

Relay hostnames are limited to 171 characters. One exception applies: if the accepted relay hostname
exceeds that limit, no relay CA exists, and the relay hostname is the only changed setting, hubd
accepts the validated shorter hostname at startup. This cannot replace an installed CA. Update the
hostname's DNS and front configuration before that startup.

Changing the database path selects another database. Its internal configuration record cannot prove
that it is the installation you intended to select. Use the existing backup and installation
procedures when moving a hub, including its file storage and encryption key.
