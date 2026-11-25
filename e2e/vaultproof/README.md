# GCP credential proofs

The live proof runs on an operator-designated test machine with an authenticated human `gcloud`
login. It impersonates two existing test service accounts, then supplies their derived credentials
through separate loopback token-exchange endpoints and explicit ADC configuration. It does not read
service-account key files or require Google workload-identity pools.

Ordinary CI tests the credential client and token-exchange boundary through real loopback HTTP. Live
cloud proofs are explicit operator runs: missing credentials or permissions fail rather than skip.

## Prerequisites

- Google Cloud CLI on PATH, logged in as the operator.
- Token Creator granted to the operator on both test service accounts.
- Both service accounts can read a private Artifact Registry repository containing a test image.
- For Terraform, a dedicated GCS bucket with object access for both accounts.
- Terraform from this directory's pinned devbox configuration.

Run from the checkout root, on the test machine. All argument values below are non-secret:

```fish
make vault-proof VAULT_PROOF_ARGS="-mode gcloud -project PROJECT -account-a ACCOUNT_A -account-b ACCOUNT_B -repository REGION-docker.pkg.dev/PROJECT/REPOSITORY"
devbox run --config e2e/vaultproof/devbox.json -- make vault-proof VAULT_PROOF_ARGS="-mode terraform -bucket TEST_BUCKET -project PROJECT -account-a ACCOUNT_A -account-b ACCOUNT_B -repository REGION-docker.pkg.dev/PROJECT/REPOSITORY"
```

The default real token lifetime is 60 seconds to make expiry observable without a fifteen-minute
wait. This is a proof parameter; the approved sandbox runtime lifetime is fifteen minutes.

## What is asserted

**gcloud:** two concurrent processes retrieve the exact tokens Google issued for the expected
accounts and read the private repository. After actual token expiry, fresh invocations repeat both
checks and must cause credential renewal. Token comparison stays in memory.

**Terraform:** two concurrent `apply` commands each read the repository, wait for the actual issued
token's expiration through a `terraform_data` provisioner, and perform another provider read. Both
use real GCS state backends. Each must cause issuance after its wait began; a token obtained during
initialization alone cannot satisfy the assertion. The only managed resource is local Terraform
data, not cloud infrastructure. Provider/backend setup belongs to the fixture.

The fixture inherits only executable-path, temporary-directory, locale, TLS trust and proxy
settings. Provider/backend credential overrides, Terraform argument injection, debugging and
emulator settings are excluded. Both commands share one guest HOME containing a deliberately invalid
well-known ADC file. The explicit per-command ADC configuration must override it. Google SDKs use
the local RFC 8693 exchange; gcloud additionally uses its RFC 7662 introspection endpoint to name
the identity. The invocation capability is local and ephemeral; Google still issues the final
tokens.

The earlier metadata-only experiment exposed that Go's ADC discovery reads
`$HOME/.config/gcloud/application_default_credentials.json` independently of CLOUDSDK_CONFIG.
Explicit ADC configuration resolves that precedence problem without requiring the runtime helper to
replace the command's HOME. The metadata-only implementation has been removed.

Local temporary files are removed after the run. Terraform state remains under a unique test-run
prefix in the dedicated bucket; remove that test state and bucket when the fixture is retired.

## Scope

The proof covers concurrent gcloud profiles and same-process Terraform applies acquiring fresh
Google credentials across token expiry, with private registry reads and GCS state writes. It does
not cover custom-client OAuth callbacks, a real sandbox's network and proxy boundary, or refresh
inside BuildKit.
