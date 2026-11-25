# Rename Fleet credentials without replacing their identities

Status: accepted 2026-10-22

## The Problem

Fleet credentials need editable labels without changing the machine-access identities they
represent.

## Options Considered

- **Allow label-only updates; rotate keys by creating a replacement and reassigning machines.**
- Replace private key material under an existing credential ID.

## Rationale

Machines reference credential IDs, while operators install public keys on remote machines manually.
Replacing material under an existing ID would change authentication for every referencing machine
without updating those remote installations. A label-only rename preserves the identity, machine
references and signing behavior, and needs no topic restart or cancellation of approvals and
permits.

## Notes

Rotation uses existing creation and machine-editing operations, ending with deletion of the old
credential once no machine references it.

Settings adds credential management alongside, not instead of, the
[machine editor's credential workflow](0008-save-fleet-credentials-before-machine-configuration.md).
Private keys remain write-only and encrypted in hubd. Fleet and sandbox SSH stores remain separate.
Label validation and uniqueness rules remain unchanged. Mutations retain the
[Fleet write-recovery contract](0007-reload-fleet-inventory-after-unconfirmed-writes.md).
