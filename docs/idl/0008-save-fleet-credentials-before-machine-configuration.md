# Save Fleet credentials before machine configuration

Status: accepted 2026-10-20

## The Problem

An operator needs a new login public key to install on a target before completing its Fleet machine
configuration, without supplying an existing private key.

## Options Considered

- Create the credential and machine in one submission, then reveal the public key.
- Generate the private key in the browser and upload it.
- **Create or import the credential explicitly in the machine editor before saving the machine.**

## Rationale

Separate actions expose the public key before machine submission and leave incomplete machine fields
out of credential validation. hubd generates Ed25519 keys and delegates persistence to the existing
import path, retaining encrypted storage, identity separation and revision checks without putting
generated private material in the browser.

Create, Import and Existing tabs select one active credential. Canceling a machine draft or failing
to save it does not delete a committed credential; Existing can reuse it. Automatic cleanup would
discard a key the operator may already have installed on the target. Per-tab label drafts follow the
live machine name until first edited, while committed labels remain unchanged.

## Notes

The operator installs the public key through trusted access. Fleet does not provision a target or
edit its authorized_keys. Both host and sandbox topics use the same hubd signing path without
receiving private key material. Unconfirmed writes follow
[the explicit inventory-reload rule](0007-reload-fleet-inventory-after-unconfirmed-writes.md).
