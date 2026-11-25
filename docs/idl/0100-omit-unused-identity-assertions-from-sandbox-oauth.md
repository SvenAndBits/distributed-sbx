# Omit unused identity assertions from sandbox OAuth

Status: accepted 2026-11-21

## The Problem

Antigravity requests the OpenID scope in its native authorization-code flow. The sandbox OAuth proxy
replaces the access and refresh tokens, but a provider can also return a signed identity assertion
as `id_token`. The pinned runtime forwards this unrecognized field to the guest.

## Options Considered

- Let the guest keep the assertion because it is not the access or refresh token.
- Reuse the device-poll protections or minted-secret handling.
- **Extend the Microsandbox fork with an opt-in token-response filter that omits unused credential
  fields before delivery.**

## Rationale

Accounting for all returned credentials is part of the grant boundary, even when their audience or
use differs. Device polling and minted secrets are designed to retain and substitute credentials for
later requests. The broker has no use for an omitted assertion. Omission keeps the signed value out
of the guest without storing it or creating another replay path. The operator approved the fork
change and a new field on its existing Rust `OAuthSecret` type.

## Notes

- The runtime and Go SDK ship together, as with
  [IDL 0071](0071-read-sandbox-file-ranges-through-offset-reads-in-the-microsandbox-fork.md).
  Existing grants remain unchanged. A tool that cannot enforce an opted-in filter must refuse the
  saved grant, not silently discard the policy.
- The official CLI owns sign-in and originates provider requests. The proxy substitutes credentials
  only for the harness's authorized traffic. Distributed does not use the account as a separate
  model client or as the source of an unattended quota poll.
- Prove authorization-code exchange, renewal and error handling with synthetic responses before
  attempting real sign-in. If the CLI requires the omitted assertion, do not pass the signed value
  through to the guest to make sign-in succeed.
