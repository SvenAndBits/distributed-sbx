# OpenCode contracts

Baseline: OpenCode 2.2.6, source `dc2ffcf8bf26f9e669b6aa22b95f50e12be15e06`. Upstream material is
MIT licensed; see `LICENSE-opencode`.

- `../opencode-2.2.6-schema.sql` is the full DDL and schema migration journal from a fresh, isolated
  normal foreground CLI service. It contains no project, conversation, account, credential, KV,
  instruction, permission or event rows. Only tests embed it, through `opencodetest.Store`, where
  running the pinned binary is not possible; production code never creates an OpenCode store.

`generate/generate.mjs` is development-only tooling. It is not imported, invoked or shipped by the
node. Run `make opencode-fixtures` from the repository root to generate the fixture. Generation
starts the checksum-pinned standalone CLI with temporary HOME/XDG directories and exports only
schema definitions and schema journal rows. All temporary native data is discarded.
