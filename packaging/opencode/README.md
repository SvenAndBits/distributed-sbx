# Standalone OpenCode CLI

`install.sh DESTINATION [TARGET]` downloads the official OpenCode 2.2.6 standalone archive, checks
its pinned SHA-256 digest, checks the executable's version and atomically installs it. Failed
downloads or checks leave an existing destination unchanged and remove temporary files. It does not
change PATH, shell configuration or services. The CLI embeds its runtime; Node is not required.

`make opencode-v2-install` installs to `bin/opencode/opencode` and the proof and fixture targets
export that absolute path as `OPENCODE_V2_BINARY`. Container builds run the same installer on the
target architecture, including arm64 under emulation. All image builds use the repository root as
their build context.

Linux supports glibc and musl on amd64 and arm64; macOS supports Intel and Apple silicon. x64 uses
the baseline CPU artifact, which also supports AVX2 machines. Optional explicit targets are
`linux-x64-baseline`, `linux-arm64`, `linux-x64-baseline-musl`, `linux-arm64-musl`,
`darwin-x64-baseline` and `darwin-arm64`.

Downloads use `https://github.com/anomalyco/opencode/releases/download/v2.2.6/` followed by
`opencode-TARGET.tar.gz` on Linux or `opencode-TARGET.zip` on macOS. Digests are recorded from the
official
[release asset metadata](https://api.github.com/repos/anomalyco/opencode/releases/tags/v2.2.6) and
agree with the release's `SHA256SUMS` asset. Installation never downloads a digest to trust at
runtime. Updating the version requires reviewing every platform digest and the paired TypeScript
package pins together. Plugin, schema, core and client dependencies remain in pnpm workspaces.
