# `app` is also a directory, so it has to be said out loud: without this, make
# looks at app/, finds it newer than nothing, and declares it up to date.
.PHONY: help setup fmt lint plugins plugins-present vet-tags licence-check test build guest-image runtime app darwin-hubd sandbox-node deb tarball brew image ci e2e-update-releases e2e-vm-update e2e-vm-install e2e-sandbox-package e2e-browser e2e-checkout sandbox-smoke sandbox-docker sandbox-build sandbox-import doctor-docker change golden icons fonts clean

# Where the Go is. The local x/vt module is patched here because resize reflow
# needs emulator state its public API does not expose. gofumpt takes directories
# rather than package patterns, and pointing it at `.` would walk node_modules.
GO_PATHS = claudedesktop daemon doctor e2e filedetails fleet hubd logging protocol relayhttp setup sshkeys tunnel vault third_party/charmbracelet/vt

# What everything built here calls itself.
#
# The tag, with its `v` dropped because a Debian version has to start with a
# digit — and, away from a tag, something that still says which commit it was.
# A release overrides this rather than trusting whatever the checkout looks like.
# Release tags only: a pre-release tag near HEAD would otherwise name a dev
# build after an alpha it is not.
VERSION ?= $(shell git describe --tags --match 'v*' --exclude 'v*-*' --dirty 2>/dev/null | sed 's/^v//' \
	|| echo 0.0.0+unknown)
ifeq ($(VERSION),)
VERSION := 0.0.0+$(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
endif

# Stamped into the binary, and stripped: the version is the only thing a user
# can quote back at us, and a debug table is not what a daemon ships for.
LDFLAGS = -s -w -X main.version=$(VERSION)

help: ## Show this help
	@grep -hE '^[a-z-]+:.*?## ' $(MAKEFILE_LIST) | awk -F':.*?## ' '{printf "  %-8s %s\n", $$1, $$2}'

# What the plugin bundles are built from, installed on demand.
#
# Rules rather than lines in `setup`, because `make plugins` has to work from a
# clean checkout and half the jobs that bundle the plugins never run `setup`: a
# fresh tree installs what it needs on the way to the bundle, and a tree that
# already has it does nothing. The stamps are what make compares — a
# directory's timestamp moves for reasons that are not an install — and each
# sits inside its own node_modules, so removing those removes the stamp with
# them.
#
# The plugin package owns its bundler and locked dependencies. OpenCode supplies
# the external native runtime imports.
LOGIN_PLUGIN_MODULES = daemon/sandbox/opencodelogin/node_modules/.installed

$(LOGIN_PLUGIN_MODULES): daemon/sandbox/opencodelogin/package.json daemon/sandbox/opencodelogin/pnpm-lock.yaml
	cd daemon/sandbox/opencodelogin && pnpm install --frozen-lockfile
	@touch $@

# The hub's own dependencies, which is all the browser suite installs.
.PHONY: web-setup
web-setup: ## Install the hub's dependencies
	cd web && pnpm install --frozen-lockfile

setup: $(LOGIN_PLUGIN_MODULES) web-setup ## Install project dependencies (toolchains come from devbox)
	go mod download
	cd app && pnpm install --frozen-lockfile

.PHONY: cgroup-test
cgroup-test: ## Test sandbox process placement in real delegated CPU trees
	@command -v systemd-run >/dev/null || { echo "cgroup-test requires systemd-run and a running systemd user manager" >&2; exit 1; }
	@systemctl --user show-environment >/dev/null || { echo "cgroup-test requires a running systemd user manager" >&2; exit 1; }
	@mkdir -p bin
	$(GO_TEST) -c -tags cgrouptree -o bin/cgroup.test ./daemon/cgroup/
	$(GO_TEST) -c -tags cgrouptree -o bin/cgroup-pty.test ./daemon/pty/
	$(GO_TEST) -c -tags cgrouptree -o bin/cgroup-node.test ./daemon/node/
	CGO_ENABLED=1 $(GO_TEST) -c -tags 'sandboxvm cgrouptree microsandbox_ffi_path' -o bin/cgroup-vm.test ./daemon/sandbox/vm/
	# Keep Go drivers outside the scopes: +cpu requires an empty unit root.
	# Separate scopes prevent tests from reusing or modifying another package's tree.
	cd daemon/cgroup && $(CGROUP_RUN) $(abspath bin/cgroup.test) $(CGROUP_TEST_FLAGS) -test.run 'Cgroup|DelegatedTree'
	cd daemon/pty && $(CGROUP_RUN) $(abspath bin/cgroup-pty.test) $(CGROUP_TEST_FLAGS) -test.run 'Cgroup|DelegatedTree'
	cd daemon/node && $(CGROUP_RUN) $(abspath bin/cgroup-node.test) $(CGROUP_TEST_FLAGS) -test.run 'Cgroup|DelegatedTree'
	cd daemon/sandbox/vm && $(CGROUP_RUN) $(abspath bin/cgroup-vm.test) $(CGROUP_TEST_FLAGS) -test.run '^TestManagerAdoptsMachine$$'

CGROUP_RUN = systemd-run --user --scope -p Delegate=yes --quiet $(if $(GO_CORES),env GOMAXPROCS=$(GO_CORES))
CGROUP_TEST_FLAGS = -test.v -test.count=1 -test.timeout=20m $(if $(GO_CORES),-test.parallel=$(GO_CORES))

.PHONY: opencode-v2-proof opencode-v2-install
OPENCODE_V2_BINARY := $(abspath bin/opencode/opencode)
export OPENCODE_V2_BINARY

opencode-v2-install: $(OPENCODE_V2_BINARY) ## Install the checksum-pinned standalone OpenCode CLI

$(OPENCODE_V2_BINARY): packaging/opencode/install.sh
	bash packaging/opencode/install.sh "$@"

.PHONY: opencode-fixtures
opencode-fixtures: opencode-v2-install ## Refresh the native OpenCode schema-only fixture
	cd daemon/opencodetest/testdata/generate && node generate.mjs

opencode-v2-proof: plugins opencode-v2-install ## Prove the pinned V2 runtime in isolated homes
	OPENCODE_V2_BINARY="$(OPENCODE_V2_BINARY)" \
		DISTRIBUTED_SHARE_DIR="$(abspath $(PLUGIN_DIR))" \
		go test $(GO_RACE_FLAGS) -tags opencodev2 ./packaging/opencode ./daemon/opencodeserver ./daemon/sandbox/vm -count=1 -v

.PHONY: vault-proof
vault-proof: ## Run an explicit live GCP credential proof (VAULT_PROOF_ARGS selects fixture)
	go run ./e2e/vaultproof $(VAULT_PROOF_ARGS)

fmt: ## Format everything, in place
	gofumpt -w $(GO_PATHS)
	dprint fmt
	go mod tidy
	cd web && pnpm exec biome check --write .
	cd daemon/sandbox/opencodelogin && ../../../web/node_modules/.bin/biome check \
		--config-path ../../../web/biome.json --write src build.mjs build.test.mjs ../../../packaging/vault.test.mjs ../../../.github/cla
	cd app && ../web/node_modules/.bin/biome check --config-path ../web/biome.json --write \
		package.json playwright.config.mjs playwright.local.config.mjs playwright.packaged.config.mjs pnpm-workspace.yaml assets scripts src tests tsconfig.json

# golangci-lint's cache, one per worktree instead of one per machine.
#
# It defaults to ~/.cache/golangci-lint, shared by every checkout on the
# machine, and nothing in a key says where the files were: a package's entry is
# keyed on its import path and the content of its files, which two worktrees of
# this repository at the same commit have identically. What is *stored* under
# that key is each issue as the run that found it saw it, absolute path and all
# — and `//nolint` is applied afterwards, by reading that path back off the
# disk. So a lint in the second worktree is served the first one's issues, and
# while both exist the directives are still found and it looks fine. Delete the
# first worktree and they cannot be: 55 issues this tree suppresses on purpose
# are reported at once, against a directory that no longer exists.
#
# A cache the worktree owns cannot be handed anybody else's paths, which is the
# whole of the bug — the alternatives do not reach it. Relative paths are not
# ours to choose: go/packages hands back absolute directories whatever we pass.
# Invalidating on a missing path means finding the entries first, and the tool
# offers `cache clean` and nothing narrower — throwing the whole cache away on
# every lint, which is the cache's entire purpose thrown with it.
#
# The cost is a cold run per worktree: 7s against 0.6s warm, once, and every
# lint after it is warm. It stays small because the expensive half — type
# checking, dependency builds — is GOCACHE's, and GOCACHE is still shared.
#
# Inside the worktree rather than under ~/.cache keyed by path, so removing the
# worktree removes the cache with it. That is the same deletion this comment is
# about, arriving at the right answer instead of the wrong one.
export GOLANGCI_LINT_CACHE = $(CURDIR)/.cache/golangci-lint

# `plugins` first, and the reason is web's `tsc --noEmit` below: it typechecks
# `web/testing/opencode-guest-auth.test.ts`, which imports the login plugin's
# installed dependencies. Without them a clean checkout fails the typecheck on a
# module that is not there.
lint: plugins web-build ## Format check, vet, lint, typecheck
	@test -z "$$(gofumpt -l $(GO_PATHS))" || { echo "gofumpt: files need formatting:"; gofumpt -l $(GO_PATHS); exit 1; }
	dprint check
	knope --validate
	@grep -qx 'ignore_conventional_commits = true' knope.toml || { \
	  echo "lint: knope.toml must set ignore_conventional_commits = true."; \
	  echo "lint: knope ignores a key it does not recognise without a word, so a"; \
	  echo "lint: typo there silently puts commit subjects back in charge of the"; \
	  echo "lint: version, and --validate does not catch it."; exit 1; }
	@! grep -nE '^command = ".*(&&|\bcd )' knope.toml || { \
	  echo "lint: a knope Command step is written as a shell one-liner."; \
	  echo "lint: knope runs each one itself, so \`cd\` is looked up as a program"; \
	  echo "lint: and dies naming nothing, while \`&&\` is passed on as an argument"; \
	  echo "lint: and the command quietly does the wrong thing. --validate accepts"; \
	  echo "lint: both, and a release is where you would find out."; exit 1; }
# govet covers the default Go vet analyzers in each golangci-lint run below.
	$(MAKE) vet-tags
	$(MAKE) licence-check
	# Worktrees share golangci-lint's lock; wait for another runner without skipping lint.
	golangci-lint run --allow-serial-runners
# vt's lint config excludes upstream files; keep vet coverage for those files.
	cd third_party/charmbracelet/vt && go vet ./...
	cd third_party/charmbracelet/vt && golangci-lint run --allow-serial-runners
	cd web && pnpm exec biome ci .
	cd web && node scripts/check-playwright-browsers.mjs
	cd web && pnpm exec tsc --noEmit
	cd daemon/sandbox/opencodelogin && ../../../web/node_modules/.bin/biome ci \
		--config-path ../../../web/biome.json src build.mjs build.test.mjs ../../../packaging/vault.test.mjs ../../../.github/cla
	cd app && ../web/node_modules/.bin/biome ci --config-path ../web/biome.json \
		package.json playwright.config.mjs playwright.local.config.mjs playwright.packaged.config.mjs pnpm-workspace.yaml assets scripts src tests tsconfig.json
	cd app && pnpm build

# Build tags keep the microsandbox SDK out of every other build, so `go vet
# ./...` never compiles the files behind them and a changed signature reaches
# only whoever next runs the hardware suite. Three have slipped past that way.
# Vet is enough: it type-checks without linking the Rust runtime, so this needs
# no hardware and belongs in `lint`. The combinations are the ones the sandbox
# targets below build with.
SANDBOX_TAGS = \
	'sandboxvm microsandbox_ffi_path' \
	'sandboxvm sandboxssh microsandbox_ffi_path' \
	'sandboxvm fleetvm microsandbox_ffi_path'

.PHONY: relay-policy-test
relay-policy-test: ## Check macOS relay refusal and ordinary listener stats
	@test "$$(go env GOOS)" = darwin || { echo "relay-policy-test requires macOS"; exit 1; }
	go test $(GO_RACE_FLAGS) ./daemon/stats -run 'Test(RelayPlatformPolicy|TCPDestinationRefusesIncompleteInventory|AListeningSocketIsFoundUnderItsProcess|PortsAreOnlyReportedForTheProcessesAskedAbout)$$'
	go test $(GO_RACE_FLAGS) ./daemon/node ./daemon/httpapi -run '^TestRelayDarwin'

.PHONY: macos-process-test
macos-process-test: ## Check native process cleanup
	go test $(GO_RACE_FLAGS) ./daemon/pty ./daemon/node -run 'TestIdentity|TestEnding|TestTheFreeze|TestTheTree|TestAKill|TestTerminal|TestAncestry|TestFreezeConfirms|TestRootGroup|TestKillForegroundBeforeTerminalLeader' -count=1

.PHONY: macos-golden-clone-test
macos-golden-clone-test: ## Prove native clonefile and ext4 growth on macOS (requires installed Homebrew e2fsprogs)
	@test "$$(go env GOOS)" = darwin || { echo "macos-golden-clone-test requires macOS" >&2; exit 1; }
	@command -v brew >/dev/null || { echo "macos-golden-clone-test requires Homebrew and its installed e2fsprogs formula" >&2; exit 1; }
	@set -eu; \
	keg="$$(brew --prefix --installed e2fsprogs)"; \
	for tool in mke2fs e2fsck resize2fs dumpe2fs debugfs; do \
		test -x "$$keg/sbin/$$tool" || { echo "macos-golden-clone-test requires $$keg/sbin/$$tool" >&2; exit 1; }; \
	done; \
	PATH="$$keg/sbin:$$PATH" CC=/usr/bin/clang CGO_ENABLED=1 DISTRIBUTED_REQUIRE_NATIVE_CLONE=1 \
		go test $(GO_RACE_FLAGS) -count=1 -v -run '^TestCloneExt4$$' ./daemon/sandbox/storage

# Every Go module linked into a shipped command, on every shipped platform and
# build-tag set, has a licence file with an allowed licence (IDL 0115). The
# packaging writes the same texts into every package as THIRD_PARTY_NOTICES.
licence-check: ## Check the licences of the Go modules linked into shipped commands
	packaging/third-party-notices.sh --check

vet-tags: ## go vet every sandbox build-tag combination
	@for tags in $(SANDBOX_TAGS); do \
	  echo "go vet -tags $$tags ./..."; \
	  go vet -tags "$$tags" ./... || exit 1; \
	done

# How much of this machine the tests may use, decided by the clock.
#
# MODE=noise-optimized, the default, is one core from 19:00 to 07:00 and the
# whole machine the rest of the time: an overnight run shares the machine with
# whatever else is on it, and a run somebody is waiting for does not.
# MODE=performance never caps. CORES=n on the command line beats both. Neither
# applies to the tests under `make ci` or in CI: only `make GO_CORES=n` moves
# the Go cap there.
#
# In CI the Go tests use every processor, never more than eight. Under
# `make ci` on a developer machine, whatever the hour, they run at half the
# processor count, at least one and never more than eight: uncapped on a
# 12-core machine this suite times `daemon/pty` out and gets a `vault/exec`
# test killed, while the same tree is green on a CI runner.
#
# Eight is a memory ceiling, not a speed: `-parallel` defaults to the core
# count, and a package like `hubd/api` — a store, a server and a race detector
# per parallel test — is 5 GiB at 12 and 13 GiB at 32.
#
# A CI job runs alone on its GitHub-hosted runner, so CI takes all of its
# processors; vitest likewise runs on all its workers in CI and on half under
# `make ci`, and its workers are small, so no ceiling.
#
# Both levers, because the Go runtime's alone is the weakest: -p is how many
# packages run at a time and -parallel how many tests within one, and those are
# what actually multiply.
#
# Two rather than one. One core is a different suite, not a slower one: the race
# detector finds races by running things at the same time, and running on one P
# can starve time-sensitive tunnel tests.
#
# What the cap costs at all: the race detector
# finds races by running things at the same time, so it becomes a weaker
# detector rather than a stricter one — and these suites wait on real clocks,
# which starving them does not stop. A failure at 03:00 that will not reproduce
# at noon is that, and `MODE=performance` is how to tell. Which is why the cap
# announces itself rather than being read off a Makefile afterwards.
MODE ?= noise-optimized

# CI: every processor online, at most eight. `make ci` elsewhere: half of them,
# at least one and at most eight. See above.
CI_CORES := $(shell getconf _NPROCESSORS_ONLN | awk '{ n = $$1 + 0; print (n > 8) ? 8 : n }')
MAKE_CI_CORES := $(shell getconf _NPROCESSORS_ONLN | awk '{ n = int($$1 / 2); print (n < 1) ? 1 : (n > 8) ? 8 : n }')
# An empty count would run the tests uncapped, past the memory ceiling above.
ifeq ($(CI_CORES)$(MAKE_CI_CORES),)
$(error getconf _NPROCESSORS_ONLN gave no processor count)
endif

ifdef CI
GO_CORES := $(CI_CORES)
CORES :=
else ifeq ($(MODE),performance)
CORES :=
else
CORES := $(shell date +%H | awk '{ print ($$1 + 0 >= 19 || $$1 + 0 < 7) ? 2 : "" }')
endif

# The `ci` goal outside CI takes the developer-machine half: see the comment
# above. A target-specific variable cannot do this — the `ifeq` below picks
# GO_TEST at parse time, before target-specific values exist — and `GO_CORES=n`
# on the command line still wins, because a command-line variable beats a
# makefile `:=`.
ifndef CI
ifneq (,$(filter ci,$(MAKECMDGOALS)))
GO_CORES := $(MAKE_CI_CORES)
endif
endif

GO_CORES ?= $(CORES)

# SQLite's translated C and libc spend most database-test CPU in race-detector
# bookkeeping. Leave those translated packages uninstrumented, with checkptr off.
# Instrument the top-level SQLite driver: its shared generic sync.Map code must
# retain atomic race hooks when the linker selects it for the rest of the binary.
# The later exact gcflags pattern overrides the broad modernc.org exemption.
# packaging/race-flags_test.sh checks deliberate races and SQLite-linked JSON.
# Go's timeout covers the entire package, including migration-heavy test setup.
# RACE=0 runs the tests without the race detector, as ci.yml does to keep hosted
# minutes down (IDL 0105). Every local run keeps it on.
RACE ?= 1
ifeq ($(RACE),0)
GO_RACE_FLAGS =
else
GO_RACE_FLAGS = -race -gcflags='modernc.org/...=-d=checkptr=0 -race=false' -gcflags='modernc.org/sqlite=-d=checkptr=0'
endif
# CI restores Go's build cache, which must not reuse cached test-pass results:
# ci.yml sets GO_TEST_FLAGS=-count=1.
# Test-only flags stay out of GOFLAGS so go build, vet and install still work.
GO_TEST_FLAGS ?=
GO_RACE = go test$(if $(GO_RACE_FLAGS), $(GO_RACE_FLAGS))$(if $(GO_TEST_FLAGS), $(GO_TEST_FLAGS)) -timeout=20m

ifeq ($(GO_CORES),)
GO_TEST = $(GO_RACE)
else
# Announced once, by the make the operator ran: `lint` recurses for `vet-tags`,
# whose own MAKECMDGOALS holds no `ci`, so a sub-make announcing this would
# announce the clock's cap under a run pinned to CI's. It runs `go vet`, not
# $(GO_TEST), so the number it computes is never used.
ifeq ($(MAKELEVEL),0)
$(info go tests capped to $(GO_CORES) core(s) — $(if $(or $(CI),$(filter ci,$(MAKECMDGOALS))),GO_CORES=n,MODE=performance or CORES=n) to lift)
endif
GO_TEST = GOMAXPROCS=$(GO_CORES) $(GO_RACE) -p $(GO_CORES) -parallel $(GO_CORES)
endif

# CI runs vitest on all its workers; `make ci` elsewhere on half, whatever the
# hour, as the Go tests do.
ifdef CI
VITEST_ARGS = run
else ifneq (,$(filter ci,$(MAKECMDGOALS)))
VITEST_ARGS = run --maxWorkers=50%
else ifneq (,$(CORES))
VITEST_ARGS = run --maxWorkers=$(CORES)
else
VITEST_ARGS = run
endif
VITEST = pnpm exec vitest $(VITEST_ARGS)

# These fixtures deliberately crash renderers; retain their cores outside the checkout.
BROWSER_FIXTURE_TESTS = src/ui/native-page.test.ts src/ui/tooltip.browser.test.ts src/ui/pdf-preview.browser.test.ts
BROWSER_FIXTURE_ARGS ?=

.PHONY: browser-fixture-test
browser-fixture-test: ## Run browser unit fixtures outside the checkout (BROWSER_FIXTURE_ARGS for filters)
	packaging/browser-fixture-test.sh $(VITEST_ARGS) $(BROWSER_FIXTURE_TESTS) $(BROWSER_FIXTURE_ARGS)

# The tests behind the sandbox build tag that boot nothing and need no runtime.
# daemon/sandbox/vm's are all of that package's tests but the ones that boot
# (SANDBOX_BOOT_TESTS, each calling sandboxtest.Require first, together with
# daemon/node/e2e's booting test), which `sandbox-docker` runs instead: SDK options, policy and stream code, and the
# manager's lifecycle over a fake runtime. daemon/cmd/distributed-node's are
# named, because the rest of that package's tests are written against the
# untagged build and are not tag-safe: the node's refusals over fake runtime
# trees. A tagged test there that boots nothing is added here, one per line.
SANDBOX_BOOT_TESTS = \
	TestPinnedGuestFileCleanup \
	TestManagedCleanupRealRuntime \
	TestManagedCleanupTransportRestart \
	TestGoldenDockerCacheRealRuntime \
	TestManagedDockerLifecycle \
	TestGuestDockerPullsWithAMintedRegistryToken \
	TestAProjectImageOutlivesTheTopicThatBuiltIt \
	TestProjectImagePreparationBootsExportedDigest \
	TestProjectImageImportAndInspectionUseTheSameRuntimeHome \
	TestGuestStdinExecReportsAScriptThatStopsReadingItsInput

SANDBOX_NODE_UNIT_TESTS = \
	TestTheReaperRefusesAMachineItCannotList \
	TestTheReaperRefusesARuntimeAtTheWrongCommit \
	TestTheReaperCreatesNothing \
	TestTheWrapperCommandResolvesARuntimeBeforeTheSDK \
	TestTheWrapperFindsItsRuntimeWithNothingInItsEnvironment \
	TestTheWrapperRefusesARuntimeAtTheWrongCommit \
	TestTheWrapperKeepsTheExecutorsRuntimeAndHome \
	TestTheWrapperRefusesMissingExecutorPaths

empty :=
space := $(empty) $(empty)

# require-tests fails when a list above names a test that does not exist: -run
# matches a renamed test's old name to nothing, and -skip skips nothing, and
# both still pass. $(1) is the list's variable, $(2) the test files to search.
define require-tests
	@missing=$$(for t in $($(1)); do grep -qs "^func $$t(" $(2) || echo $$t; done); \
	if [ -n "$$missing" ]; then echo "$(1) names tests that do not exist:" $$missing >&2; exit 1; fi
endef

.PHONY: test-names
test-names: ## Check that the sandbox test lists name tests that exist
	$(call require-tests,SANDBOX_BOOT_TESTS,daemon/sandbox/vm/*_test.go daemon/node/e2e/*_test.go)
	$(call require-tests,SANDBOX_NODE_UNIT_TESTS,daemon/cmd/distributed-node/*_test.go)

# Storage-admission fixtures need enough free space for their real disk reservation.
# Keep their temporary root separate from ordinary tests' socket paths.
SANDBOX_VM_TEST_TMPDIR ?= $(TMPDIR)

.PHONY: btrfs-profile-test
btrfs-profile-test: ## Prove pinned profile tools format and check a real btrfs image (Linux)
	bash packaging/btrfs-profile_test.sh

# Platform selection: btrfs tools are declared only for Linux, never Darwin.
ifeq ($(shell uname -s),Linux)
test: btrfs-profile-test
endif

test: plugins test-names browser-fixture-test ## Run all tests (two cores overnight; MODE=performance or CORES=n)
	DISTRIBUTED_SHARE_DIR="$(abspath $(PLUGIN_DIR))" $(GO_TEST) ./...
	cd third_party/charmbracelet/vt && $(GO_TEST) ./...
	TMPDIR="$(SANDBOX_VM_TEST_TMPDIR)" DISTRIBUTED_SHARE_DIR="$(abspath $(PLUGIN_DIR))" CGO_ENABLED=1 $(GO_TEST) -tags 'sandboxvm microsandbox_ffi_path' \
		-skip '^($(subst $(space),|,$(strip $(SANDBOX_BOOT_TESTS))))$$' ./daemon/sandbox/vm
	CGO_ENABLED=1 $(GO_TEST) -tags 'sandboxvm microsandbox_ffi_path' \
		-run '^($(subst $(space),|,$(strip $(SANDBOX_NODE_UNIT_TESTS))))$$' ./daemon/cmd/distributed-node
	packaging/release/prepare-go-major_test.sh
	packaging/release/check-version-base_test.sh
	PYTHONDONTWRITEBYTECODE=1 python3 packaging/release/release_push_test.py
	packaging/release/check-release-commit_test.sh
	$(MAKE) knope-validation-test
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s packaging/sandbox-image -p '*_test.py'
	packaging/darwin-hubd-verify_test.sh
	PYTHONDONTWRITEBYTECODE=1 python3 packaging/macos-minimum_test.py
	PYTHONDONTWRITEBYTECODE=1 python3 packaging/pnpm-native_test.py
	PYTHONDONTWRITEBYTECODE=1 python3 packaging/runtime-notices_test.py
	packaging/node-verify_test.sh
	packaging/runtime-verify_test.sh
	packaging/runtime-fetch_test.sh
	packaging/runtime-notices_test.sh
	packaging/third-party-notices_test.sh
	packaging/ci-cores_test.sh
	bash packaging/clean-worktree_test.sh
	packaging/race-flags_test.sh
	packaging/homebrew/formulae_test.sh
	packaging/licence_test.sh
	PLUGIN_DIR=$(abspath $(PLUGIN_DIR)) node --test packaging/vault.test.mjs daemon/sandbox/opencodelogin/build.test.mjs .github/cla/check.test.mjs
	packaging/maintainer-scripts_test.sh
	cd web && $(VITEST) $(addprefix --exclude=,$(BROWSER_FIXTURE_TESTS))

.PHONY: knope-validation-test
knope-validation-test: ## Test Knope validation against the CI merge checkout
	PYTHONDONTWRITEBYTECODE=1 python3 packaging/release/knope-validation_test.py

# The raw read-only guest filesystem image mounted at /opt/distributed in every
# sandboxed topic's VM — SBX-06's build-time artifact. It holds the guest Linux
# builds of distributed-node, distributed-mcp, distributed-browser,
# distributed-vault and the keyless distributed-ssh-agent. Project tools belong
# to the project's image.
#
# The guest is always Linux (the microVM runs a Linux kernel whatever the host
# is) and always CGO_ENABLED=0, a pure-Go static binary that runs on any base
# image. GUEST_GOARCH is the host's native arch because microsandbox virtualizes
# the native arch rather than emulating one, so guest arch equals host arch. A
# release that cross-builds the node for a different target arch overrides it to
# the target's arch to match.
#
# Built inside devbox, unlike the sandbox node beside it: an ext4 image is data,
# with no program interpreter and no RUNPATH, so nothing about the builder can
# be written into it. devbox is where e2fsprogs is pinned, and the pinned
# version is what makes the output byte-identical run to run.
#
# The image lands in dist/, which is gitignored — it is a build artifact, never
# committed. `LocateGuestImage` looks there after the packaged path, so the
# sandbox suites below mount what this just built without anybody exporting
# anything. Deliberately NOT a prerequisite of `build`: an untagged node never
# mounts one, and `make ci` should not pay for an image it cannot use.
GUEST_GOARCH ?= $(shell go env GOHOSTARCH)

guest-image: plugins-present ## Build the raw /opt/distributed guest filesystem image for this architecture
	VERSION=$(VERSION) packaging/guest-image.sh $(GUEST_GOARCH)

.PHONY: sandbox-image-check sandbox-image-proof
sandbox-image-check: ## Check a built default image, including agent-backed SSHSIG (IMAGE_CANDIDATE=)
	bash packaging/sandbox-image/check.sh "$(IMAGE_CANDIDATE)"

sandbox-image-proof: ## Boot real systemd and Docker on ext4 disks inside a built default image (IMAGE_CANDIDATE=)
	bash packaging/sandbox-image/prove.sh "$(IMAGE_CANDIDATE)"

# The guest OpenCode login plugin, bundled.
#
# esbuild inlines its dependencies: what lands is one self-contained minified
# file, with nothing to resolve at run time and no node_modules beside it. The
# node finds it through a share directory resolved from the running binary, so
# the output goes under `bin/` where a locally built node will look for it.
#
# Deliberately not a prerequisite of anything Go: `go build ./...` and every
# package's tests stay free of the JavaScript toolchain. The Go tests that
# install it depend on this through `test` instead, and say so when the bundle
# is absent rather than skipping.
PLUGIN_DIR ?= bin/share/distributed

plugins: $(LOGIN_PLUGIN_MODULES) ## Bundle the guest OpenCode login plugin into bin/share/distributed
	cd daemon/sandbox/opencodelogin && node build.mjs "$(abspath $(PLUGIN_DIR))/opencode-login"

# The bundles, asserted rather than built, for the targets that run outside
# devbox.
#
# The sandbox suites are cgo against the machine's own glibc and run with no
# devbox in front of them — that is the whole arrangement, and it means no
# `pnpm` and no `esbuild` on their PATH. Depending on `plugins` there made a
# JavaScript build the first thing a native run did, and it died at `pnpm: not
# found` before it booted anything.
#
# So they take this instead: the precondition, checked and named. Not a skip —
# a suite that prepared a VM without the plugin would fail inside the guest,
# minutes later, saying something else entirely.
plugins-present:
	@for bundle in opencode-login/index.js opencode-login/package.json opencode-login/THIRD_PARTY_NOTICES.txt; do \
	  test -f "$(PLUGIN_DIR)/$$bundle" || { \
	    echo "$(PLUGIN_DIR)/$$bundle is not there, and this target does not build it."; \
	    echo "It is esbuild's output over"; \
	    echo "daemon/sandbox/opencodelogin/src, and this suite runs"; \
	    echo "outside devbox on purpose — no pnpm, no esbuild. Build them first:"; \
	    echo; \
	    echo "    devbox run -- make plugins"; \
	    echo; \
	    echo "Preparing a sandboxed topic installs the opencode plugin into the guest,"; \
	    echo "and reads it from here to do it."; \
	    exit 1; }; \
	done

# The desktop callback embeds the web stylesheet, including when lint builds the
# app from a clean checkout. One shared prerequisite avoids rebuilding it for
# both lint and build in the same `make ci` invocation.
.PHONY: web-build
web-build: ## Build the shared web bundle and styles
	cd web && VERSION=$(VERSION) pnpm build

.PHONY: mock
mock: ## Build web/mock/*.mock.tsx into web/mock-dist
	@ls web/mock/*.mock.tsx >/dev/null 2>&1 || { echo "make mock: no *.mock.tsx in web/mock/"; exit 1; }
	cd web && pnpm exec vite build --config vite.mock.config.ts

# The daemons and their helpers, which is what the browser suite runs.
.PHONY: daemons
daemons: ## Build the node, its helpers and the hub daemon into bin/
	go build -ldflags "$(LDFLAGS)" -o bin/distributed-node ./daemon/cmd/distributed-node
	go build -ldflags "$(LDFLAGS)" -o bin/distributed-mcp ./daemon/cmd/distributed-mcp
	go build -ldflags "$(LDFLAGS)" -o bin/distributed-fleet ./fleet/cmd/distributed-fleet
	go build -ldflags "$(LDFLAGS)" -o bin/distributed-hubd ./hubd/cmd/distributed-hubd

build: plugins web-build daemons ## Build the binaries, the plugin bundles and the web app
	go build -ldflags "$(LDFLAGS)" -o bin/distributed-vault ./vault/cmd/distributed-vault
	go build -ldflags "$(LDFLAGS)" -o bin/distributed-doctor ./doctor/cmd/distributed-doctor
	go build -ldflags "$(LDFLAGS)" -o bin/distributed-claude-desktop ./claudedesktop/cmd/distributed-claude-desktop

app-test: web-build ## Test the desktop shell (headless — no window server)
	cd app && pnpm test

# Separate because it is the one thing in this repository that needs a display.
# Linux runs it under xvfb, on every pull request, which is where the assertions
# about the shell are actually kept honest. On a Mac it needs a logged-in
# session, so CI does not run it there — a developer with a desktop can.
app-window-test: web-build ## Drive the desktop shell in a real Electron window (APP_WINDOW_ARGS='spec.mjs --grep pattern'; needs a display)
	cd app && pnpm test:window $(APP_WINDOW_ARGS)

app: app-test ## Build the desktop app for this platform (.deb here, .dmg on a Mac)
	cd app && VERSION=$(VERSION) pnpm make
	VERSION=$(VERSION) packaging/app.sh

darwin-hubd: ## Build the macOS hub with native Keychain access
	VERSION=$(VERSION) packaging/darwin-hubd.sh

.PHONY: claude-keychain-test claude-keychain-authorize-proof-build claude-keychain-authorize-proof claude-native-refresh-proof-build claude-native-refresh-proof
claude-keychain-test: claude-keychain-authorize-proof-build claude-native-refresh-proof-build ## Exercise Claude credentials, broker and diagnostics against the real macOS Keychain
	@test "$$(go env GOOS)" = darwin || { echo "claude-keychain-test requires macOS"; exit 1; }
	CC=/usr/bin/clang CGO_ENABLED=1 go test $(GO_RACE_FLAGS) ./daemon/claudecredentials ./daemon/oauthgrant ./daemon/cmd/distributed-node ./doctor -run 'Test(Claude|NativeClaudeKeychain)' -timeout 3m
	# These tagged tests use synthetic fixtures only, never the live-provider proof.
	CC=/usr/bin/clang CGO_ENABLED=1 go test $(GO_RACE_FLAGS) -tags claude_native_refresh_proof ./daemon/oauthgrant -run '^TestProvider(ACL|AccessPolicy|HostResult|LeaseContext|Native(Metadata|Partition)|SecurityTool)' -timeout 3m

claude-keychain-authorize-proof-build: ## Compile the foreground authorization proof without displaying dialogs
	@test "$$(go env GOOS)" = darwin || { echo "claude-keychain-authorize-proof-build requires macOS"; exit 1; }
	CC=/usr/bin/clang CGO_ENABLED=1 go test -c -tags claude_keychain_authorize_proof -o bin/claude-keychain-authorize-proof.test ./daemon/cmd/distributed-node

claude-keychain-authorize-proof: claude-keychain-authorize-proof-build ## Run the temporary-Keychain authorization proof from a logged-in desktop terminal
	# Manual macOS consent must finish before the test and its cleanup return.
	DISTRIBUTED_CLAUDE_KEYCHAIN_AUTHORIZE_PROOF=1 bin/claude-keychain-authorize-proof.test -test.run '^TestNativeClaudeKeychainForegroundAuthorization$$' -test.v -test.timeout=0

claude-native-refresh-proof-build: ## Compile the separately gated real-provider refresh proof without reading credentials
	@test "$$(go env GOOS)" = darwin || { echo "claude-native-refresh-proof-build requires macOS"; exit 1; }
	CC=/usr/bin/clang CGO_ENABLED=1 go test -c -tags claude_native_refresh_proof -o bin/claude-provider-refresh-proof.test ./daemon/oauthgrant

claude-native-refresh-proof: claude-native-refresh-proof-build ## Run the explicitly authorized real-provider proof from a logged-in desktop terminal
	bin/claude-provider-refresh-proof.test -test.run '^TestNativeClaudeKeychainProviderRefreshProof$$' -test.v -test.timeout=0

.PHONY: claude-native-cli-proof
claude-native-cli-proof: ## Opt-in installed-Claude proof using one new synthetic login-Keychain item
	@test "$$(go env GOOS)" = darwin || { echo "claude-native-cli-proof requires macOS"; exit 1; }
	CC=/usr/bin/clang CGO_ENABLED=1 go test $(GO_RACE_FLAGS) -count=1 -tags claude_native_cli_proof ./daemon/claudecredentials -run '^TestNativeClaude(KeychainInstalledCLI|Proof)' -v -timeout 3m

# Run this OUTSIDE devbox, and that is not a preference: inside it the linker
# writes nix's glibc into the artifact's RUNPATH and the node runs on the
# builder and on no other machine. `packaging/node-verify.sh` refuses such a
# binary, so the mistake is loud rather than shipped.
sandbox-node: ## Build the sandbox-capable Linux node with cgo, natively — packaging cannot cross-compile it
	VERSION=$(VERSION) packaging/sandbox-node.sh

# The fork microsandbox runtime the node's package carries: msb, libkrunfw and
# the Go FFI, from the fork release setup/microsandbox.go pins. Fetched, not
# built: `packaging/runtime-fetch.sh` downloads this machine's tarball, checks
# it against `packaging/runtime.sha256` and verifies it. A tree already at the
# pin is left alone, so a warm run costs nothing. Inside devbox or out: it
# links nothing.
#
# It ends by linking the tree beside the checkout's binary, because that is the
# one place a node AND the guest wrapper it spawns both look: the wrapper is a
# child of the node and gets a harness-shaped environment, so a variable set on
# the node never reaches it, while `runtime/` beside the executable
# (setup.LocateRuntime's third place, made for the release tarball) is found by
# either with nothing set. A checkout is then sandbox-capable the same way an
# untarred release is.
runtime: ## Fetch the fork sandbox runtime and put it beside bin/distributed-node
	packaging/runtime-fetch.sh $$(go env GOHOSTOS) $$(go env GOHOSTARCH)
	mkdir -p bin && ln -sfn ../dist/runtime/$$(go env GOHOSTOS)_$$(go env GOHOSTARCH) bin/runtime

# Where the sandbox suites below take their runtime from: the tree
# DISTRIBUTED_SANDBOX_RUNTIME names, or the one `make runtime` leaves in dist/
# for this machine. Absolute, because `go test` runs in the package directory.
# The suites resolve it with the node's own resolver (`setup.LocateRuntime`),
# so an incomplete tree or one at the wrong fork commit is refused by name
# rather than discovered at the first boot.
SANDBOX_RUNTIME ?= $(abspath $(or $(DISTRIBUTED_SANDBOX_RUNTIME),dist/runtime/$(shell go env GOHOSTOS)_$(shell go env GOHOSTARCH)))

# Where the sandbox suites below take their guest filesystem image from: the
# one DISTRIBUTED_GUEST_IMAGE names, or the one `make guest-image` leaves in
# dist/ for this machine. Absolute, because `go test` runs in the package
# directory.
#
# Named outright, and not left to be discovered, because `LocateGuestImage`
# prefers the packaged image under /usr/lib/distributed to the development
# tree's — right for a node an operator installed, wrong for a suite. On a
# machine with the node's package installed, a suite that discovered its image
# would boot whichever guest binary that release shipped and prove the release
# instead of this tree. Every target below that mounts a guest image exports
# this, and the suites refuse to run without it (daemon/sandbox/sandboxtest).
# The guard is against unset, not against wrongly set: an operator who exports
# DISTRIBUTED_GUEST_IMAGE names something else on purpose, the same escape
# hatch SANDBOX_RUNTIME has.
SANDBOX_GUEST_IMAGE ?= $(abspath $(or $(DISTRIBUTED_GUEST_IMAGE),dist/guest-image/distributed-guest_linux_$(GUEST_GOARCH).img))

# The managed sandbox image `sandbox-docker` boots Docker in: this tree's recipe,
# built by Docker on this machine and handed over as a `docker save` archive
# the runtime loads without a registry, so the suite proves the recipe in the
# checkout and never a published image. The same escape hatch as the two above.
SANDBOX_MANAGED_IMAGE ?= $(abspath $(or $(DISTRIBUTED_MANAGED_IMAGE_ARCHIVE),dist/sandbox-image/distributed-sandbox_linux_$(GUEST_GOARCH).tar))

.PHONY: sandbox-managed-image
sandbox-managed-image: ## Build the sandbox image recipe and save it as the archive `sandbox-docker` loads
	mkdir -p $(dir $(SANDBOX_MANAGED_IMAGE))
	docker build $(IMAGE_BUILD_FLAGS) --platform linux/$(GUEST_GOARCH) -t distributed-sandbox:vm-suite -f packaging/sandbox-image/Dockerfile .
	docker save distributed-sandbox:vm-suite -o $(SANDBOX_MANAGED_IMAGE)

deb: plugins ## Build .deb packages for the node, the hub and the doctor, for amd64 and arm64
	VERSION=$(VERSION) packaging/debs.sh

tarball: build ## Build the release tarballs: the daemons, the doctor and the Claude Desktop helper, every platform
	VERSION=$(VERSION) packaging/tarballs.sh

brew: tarball ## Render the Homebrew formulae from the tarballs' checksums
	VERSION=$(VERSION) packaging/homebrew/render.sh

# What the images are tagged, `dev` unless somebody says otherwise.
#
# A person running `make image` wants the same predictable name every time, and
# gets it. CI wants the opposite: it shares one docker daemon between runs now,
# and a fixed tag there means two runs building different commits overwrite each
# other's image between the build and the thing that runs it.
IMAGE_TAG ?= dev
IMAGE_BUILD_FLAGS ?=

image: ## Build the hub daemon's container image (IMAGE_TAG= to name it)
	docker build $(IMAGE_BUILD_FLAGS) --build-arg VERSION=$(VERSION) -t distributed-hubd:$(IMAGE_TAG) \
		-f packaging/docker/hubd.Dockerfile .

ci: lint test build ## Exactly what CI runs

# The two releases `e2e-vm-update` moves a machine between: the rehearsal
# packages of this tree at two versions, which the suite names too. Their own
# target, so they can be built inside devbox and handed to a disposable machine
# that has no toolchain. Copied out of `dist/deb`, which
# `make deb` empties on every run.
E2E_UPDATE_RELEASES ?= dist/e2e-update

e2e-update-releases: ## Build the two releases e2e-vm-update moves a machine between, and e2e-vm-install installs the first of
	rm -rf $(E2E_UPDATE_RELEASES)
	mkdir -p $(E2E_UPDATE_RELEASES)
	for version in 0.0.1+e2e 0.0.2+e2e; do \
	  PACKAGING_REHEARSAL=1 $(MAKE) deb VERSION=$$version && \
	  cp dist/deb/*_amd64.deb $(E2E_UPDATE_RELEASES)/ || exit 1; \
	done

# The doctor moving this machine from one release to the next. The machine is
# installed from the first release and updated to the second by the packaged
# doctor, through apt and the operator's own user manager. Only a machine can
# prove that: in a container the doctor reads every component as
# container-owned and plans nothing.
#
# It installs packages and enables a user unit on the machine it runs on, and
# refuses one that already has a node. Run it on a disposable machine only;
# CI does not run it.
e2e-vm-update: e2e-update-releases ## The packaged doctor updates this machine from one release to the next (installs on this machine; a throwaway guest only)
	cd web && DISTRIBUTED_UPDATE_RELEASES=$(abspath $(E2E_UPDATE_RELEASES)) \
		pnpm exec vitest run --config vitest.vm.config.ts e2e-vm/doctor-update.test.ts

# The doctor installing everything on this machine: the packaged doctor's
# `install` wizard answered through a terminal, then apt, the system hub, the
# node as the operator's user unit enrolled with it, and the doctor's check of
# the result. Only a machine can prove that, for the reasons above.
#
# It installs packages, puts a stand-in systemd-creds in /usr/local/bin and
# turns lingering on, on the machine it runs on, and refuses one that already
# has a node. Run it on a disposable machine only; CI does not run it.
e2e-vm-install: e2e-update-releases ## The packaged doctor installs everything on this machine (installs on this machine; a throwaway guest only)
	cd web && DISTRIBUTED_UPDATE_RELEASES=$(abspath $(E2E_UPDATE_RELEASES)) \
		pnpm exec vitest run --config vitest.vm.config.ts e2e-vm/doctor-install.test.ts

# The packaged smoke: the sandbox-capable node's .deb, named by
# DISTRIBUTED_NODE_DEB, installed through apt on this machine and run as the
# operator's user unit, sandboxing a topic into a microVM through a hub on
# loopback, and running a command in a terminal on it. Every other real-VM suite is a Go test binary linked against the
# runtime by its own build tags; this is the one that proves what an operator
# installs.
#
# It needs /dev/kvm, systemd as PID 1 with a user manager for the operator, and
# DISTRIBUTED_GITHUB_TOKEN, DISTRIBUTED_GHCR_USER_NAME and DISTRIBUTED_GHCR_PAT. It refuses a
# machine that already has a node. Run it on a disposable machine only; CI
# does not run it. Linux amd64 only.
e2e-sandbox-package: ## Install the node .deb on this machine, sandbox a topic and run a command in its terminal (installs on this machine; a throwaway guest only)
	cd web && pnpm exec vitest run --config vitest.vm.config.ts e2e-vm/sandbox-package.test.ts

e2e-checkout: ## Check a real repository out with the real gh (needs gh logged in)
	go test -tags realgh -count=1 ./daemon/projects/

# The sandbox's real-VM smoke: one topic booted once through the production
# manager, and every guest-facing path this repository owns walked over it in
# order, ending with `distributed-node reset` sweeping it off the machine
# (daemon/sandbox/smoke). What the runtime does on its own is the fork
# release's to prove, not a boot of ours per assertion.
#
# CGO on, because the microsandbox SDK is a Rust runtime behind cgo, and the tag
# keeps it out of every other build. Outside devbox, on the machine's own
# glibc, like every build that links the runtime — so nothing here builds
# JavaScript: `devbox run -- make plugins` first, because preparation installs
# the opencode plugin into the guest out of this tree's bundle, named through
# DISTRIBUTED_SHARE_DIR. `-count=1` because the subject is the machine and a
# cached pass proves nothing about one. The package timeout is above the smoke's
# own budget, so a hang is reported by the step that hung.
#
# The guest filesystem image and the runtime are named outright
# (SANDBOX_GUEST_IMAGE, SANDBOX_RUNTIME): discovered instead, an installed node
# package's would win and the run would prove that release. The data root is
# one of the suites' own, SANDBOX_DATA_DIR, with the runtime home under it: the
# smoke's reset sweeps every sandbox under the node's prefixes, and under the
# default data root that is a real node's too. Short, because the runtime
# derives Unix socket paths from it and Linux caps those at 108 bytes,
# including the runtime's derived lifecycle endpoints; kept between runs, so
# pulled images are.
SANDBOX_DATA_DIR ?= /tmp/distributed-sb

SANDBOX_SMOKE_IMAGE_ARCHIVE ?= $(abspath dist/smoke-image/image.tar)

.PHONY: sandbox-smoke-image
sandbox-smoke-image: ## Build the smoke's Git and distro-trust fixture image
	mkdir -p "$(dir $(SANDBOX_SMOKE_IMAGE_ARCHIVE))"
	docker build $(IMAGE_BUILD_FLAGS) --iidfile "$(dir $(SANDBOX_SMOKE_IMAGE_ARCHIVE))image-id" -f packaging/smoke-image/Dockerfile .
	docker image save --output "$(SANDBOX_SMOKE_IMAGE_ARCHIVE)" "$$(cat "$(dir $(SANDBOX_SMOKE_IMAGE_ARCHIVE))image-id")"

sandbox-smoke: guest-image plugins-present sandbox-smoke-image sandbox-managed-image ## Guest-facing paths and topic lifecycles (needs Docker, hardware virtualisation and the runtime: `make runtime` first, or DISTRIBUTED_SANDBOX_RUNTIME=)
	CGO_ENABLED=1 \
	DISTRIBUTED_SNAPSHOT_IMAGE_ARCHIVE=$(SANDBOX_MANAGED_IMAGE) \
	DISTRIBUTED_SMOKE_IMAGE_ARCHIVE=$(SANDBOX_SMOKE_IMAGE_ARCHIVE) \
	DISTRIBUTED_SANDBOX_RUNTIME=$(SANDBOX_RUNTIME) \
	DISTRIBUTED_GUEST_IMAGE=$(SANDBOX_GUEST_IMAGE) \
	DISTRIBUTED_SHARE_DIR=$(CURDIR)/$(PLUGIN_DIR) \
	DISTRIBUTED_DATA_DIR=$(SANDBOX_DATA_DIR) \
	go test -tags 'sandboxvm microsandbox_ffi_path' -count=1 -timeout 60m -v ./daemon/sandbox/smoke/

# Managed Docker in a real VM: the managed image this tree's recipe builds,
# loaded from its `docker save` archive (SANDBOX_MANAGED_IMAGE), booted with
# Docker on through Stop, Start, Docker off and a purge, and pulling from a
# registry with a minted token; and a project image built by host Docker that
# outlives the topic that built it. Its own boot, because Docker is a
# different image and a different VM from the smoke's — the tests that boot in
# daemon/sandbox/vm and daemon/node/e2e, SANDBOX_BOOT_TESTS, which `make test`
# skips. Docker on the machine, besides everything `sandbox-smoke` needs.
sandbox-docker: guest-image plugins-present sandbox-managed-image ## Managed Docker and node-prepared project images in real microVMs (needs hardware virtualisation, runtime, ghcr.io credentials and Docker)
	CGO_ENABLED=1 \
	DISTRIBUTED_SANDBOX_RUNTIME=$(SANDBOX_RUNTIME) \
	DISTRIBUTED_GUEST_IMAGE=$(SANDBOX_GUEST_IMAGE) \
	DISTRIBUTED_MANAGED_IMAGE_ARCHIVE=$(SANDBOX_MANAGED_IMAGE) \
	DISTRIBUTED_SHARE_DIR=$(CURDIR)/$(PLUGIN_DIR) \
	DISTRIBUTED_DATA_DIR=$(SANDBOX_DATA_DIR) \
	go test -tags 'sandboxvm microsandbox_ffi_path' -count=1 -timeout 30m -v \
		-run '^($(subst $(space),|,$(strip $(SANDBOX_BOOT_TESTS))))$$' ./daemon/sandbox/vm/ ./daemon/node/e2e/

.PHONY: sandbox-golden-reflink
sandbox-golden-reflink: guest-image plugins-present sandbox-managed-image ## Golden Docker cache on an owned btrfs loopback filesystem (Linux, sudo and pinned mkfs.btrfs)
	packaging/golden-reflink-proof.sh $(MAKE) sandbox-docker -o guest-image -o sandbox-managed-image SANDBOX_BOOT_TESTS=TestGoldenDockerCacheRealRuntime

# The host-Docker project build path against the machine's real daemon: the
# persistent per-project builder, a real build into an OCI archive, and the
# hostile-Dockerfile refusals. Needs docker with buildx; fails loudly without
# one — the daemon is the thing under test.
sandbox-build: ## Prove the project Dockerfile builder against real host Docker
	go test -tags hostdocker -count=1 -timeout 15m -v ./daemon/sandbox/dockerbuild/ ./daemon/sandbox/projectimage/

# The doctor's container update against the machine's real Docker: a
# labelled container started with the options operators give `docker run`,
# recreated from a newer image, and Docker asked what it made. Needs docker;
# fails loudly without it.
doctor-docker: ## Prove the doctor's container update against real host Docker
	go test -tags hostdocker -count=1 -timeout 10m -v -run '^Test(ALabelledContainer|APrivilegedContainer|AHubContainersDatabase)' ./doctor/

# The other end of that pipeline against the FORK runtime: a real build
# staged in one owned file for real `msb image load --input`, then inspected.
# Needs docker AND the runtime — MSB_PATH names its msb — which is why it runs
# in the `sandbox-package` job after the runtime is fetched, and
# nowhere a runtime is not. Fails loudly without either.
sandbox-import: ## Prove a project build lands in the real runtime's cache
	go test -tags 'hostdocker runtimeimport' -count=1 -timeout 15m -v -run '^TestABuildLandsInTheRuntime' ./daemon/sandbox/projectimage/

.PHONY: sandbox-ssh-production
.PHONY: sandbox-fleet-ssh-production
sandbox-fleet-ssh-production: guest-image plugins-present ## Prove Fleet through the actual node, guest CLI and ordinary SSH (needs default-image archive and restricted demo PAT)
	CGO_ENABLED=1 \
	DISTRIBUTED_SANDBOX_RUNTIME=$(SANDBOX_RUNTIME) \
	DISTRIBUTED_GUEST_IMAGE=$(SANDBOX_GUEST_IMAGE) \
	DISTRIBUTED_SHARE_DIR=$(CURDIR)/$(PLUGIN_DIR) \
	go test -tags 'sandboxvm fleetvm microsandbox_ffi_path' -run '^TestFleetVM$$' -count=1 -timeout 25m -v ./e2e/fleet/

.PHONY: fleet-openssh-proof
fleet-openssh-proof: ## Prove Fleet authentication, transfers and refusal with stock OpenSSH and Dropbear
	$(GO_TEST) -tags fleetopenssh -run '^TestFleetOpenSSH' -count=1 -timeout 2m -v ./e2e/fleet/

# The SSH proof consumes a branch-built default-image archive. The companion
# proof builds FROM the versioned production base through real ghcr.io auth.
sandbox-ssh-production: guest-image plugins-present ## Prove production SSH preparation and lifecycle (needs default-image archive and restricted demo credentials)
	go test -run '^TestCompanionRuntimeObservation$$' -count=1 ./e2e/ssh/testdata/environmentclient/
	CGO_ENABLED=1 \
	DISTRIBUTED_SANDBOX_RUNTIME=$(SANDBOX_RUNTIME) \
	DISTRIBUTED_GUEST_IMAGE=$(SANDBOX_GUEST_IMAGE) \
	DISTRIBUTED_SHARE_DIR=$(CURDIR)/$(PLUGIN_DIR) \
	go test -tags 'sandboxvm sandboxssh microsandbox_ffi_path' -run '^TestSSHProductionPreparationAndLifecycle$$' -count=1 -timeout 25m -v ./daemon/sandbox/vm/
	CGO_ENABLED=1 \
	DISTRIBUTED_SANDBOX_RUNTIME=$(SANDBOX_RUNTIME) \
	DISTRIBUTED_GUEST_IMAGE=$(SANDBOX_GUEST_IMAGE) \
	DISTRIBUTED_SHARE_DIR=$(CURDIR)/$(PLUGIN_DIR) \
	go test -tags 'sandboxvm sandboxssh microsandbox_ffi_path' -run '^Test(ProductionSandboxYAML|HubCompanionProductionLifecycle)$$' -count=1 -timeout 25m -v ./e2e/ssh/

.PHONY: relay-fixture-test relay-browser-test relay-electron-test
relay-fixture-test: ## Check relay browser fixture rollback with real files and listeners
	cd web && node --test scripts/relay-fixture.test.mjs

RELAY_BROWSER_ARGS ?=
relay-browser-test: relay-fixture-test ## Prove localhost cookies in Chromium and Firefox (Linux, temporary CA trust)
	cd web && pnpm exec playwright test --config playwright.local.config.mjs $(RELAY_BROWSER_ARGS)

relay-electron-test: ## Prove localhost cookies in Electron native networking (Linux)
	cd app && node scripts/test-window.mjs --config playwright.local.config.mjs

BROWSER_ARGS ?=

e2e-browser: plugins web-build daemons ## Run browser tests (BROWSER_ARGS='--workers=1 spec.ts')
	cd web && VERSION=$(VERSION) pnpm exec playwright test --project=chromium --output=test-results/artifacts $(BROWSER_ARGS)

# Two ways in, because knope only has one.
#
# `knope document-change` asks which kind of change it is, asks for a one-line
# summary, writes the file and stops. It is a prompt and nothing else: version
# 0.23 gives the subcommand no arguments and no flags, and answering it from a
# pipe dies with "The input device is not a TTY". Most of what writes change
# files here has no terminal, which is why every recent one in `.changeset/` was
# written by hand — `make` being the entrypoint stops being true at the target
# nobody can run.
#
# So TYPE= and SUMMARY= write the same file the prompt would. The front matter,
# knope's own slug of the summary for the name, and a heading. Matching knope
# matters more than matching the files already in `.changeset/`, which are
# hand-written approximations of it from the days this could not be run without
# a terminal.
#
# The slug is knope's rule, read off knope rather than guessed at: lowercase,
# `-` and whitespace to `_`, everything that is not then an ASCII letter, digit
# or `_` dropped outright — `file's` becomes `files` and `Café` becomes `caf` —
# runs of `_` collapsed, and the edges left exactly as that leaves them. In
# LC_ALL=C, because `[a-z]` is a collation range: without it the same summary
# names one file on a laptop and another on a runner, which is a worse bug than
# the one this target exists to fix.
#
# In the environment, and only there, because a summary is text somebody else
# wrote — pasted out of a bug report, or produced by an agent.
# `make change SUMMARY='$(shell rm -rf ~)…'` runs it: make expands a variable
# given on its command line, and it does so whatever this file says, including
# in a makefile that never mentions the variable at all. There is no fixing that
# from in here, so the other form is refused instead — by `$(origin )`, which
# answers where the variable came from without expanding it, and which make
# reads before it expands anything in the recipe. Handed over in the environment
# the same text reaches the recipe as the bytes that were typed, and `$(value )`
# asks whether it is set without expanding it either.
#
# A conditional is read whatever is being built, so the refusal is scoped to
# `change` being asked for. `TYPE` is a common enough name for somebody's alias
# or CI line to carry one, and `make build TYPE=x` failing with a sentence about
# change files is a coupling nobody would guess at from the error.
#
# `###` where knope writes `#`: knope re-levels every heading in a change file
# to `####` on its way into CHANGELOG.md, so the level in the file decides
# nothing and this is what the files here already use. What the level does
# decide is heading or no heading — a change file with no heading at all
# becomes a bullet, which is the right shape for a small thing and is reached
# by deleting this line rather than by never writing one.
#
# Replace the generated placeholder with a brief technical description.
# CI rejects change files that still contain the placeholder.
change: ## Write a change file for the change you just made (TYPE= SUMMARY= in the environment without a terminal)
ifeq ($(strip $(value TYPE)$(value SUMMARY)),)
	knope document-change
else
ifneq ($(filter change,$(MAKECMDGOALS)),)
ifneq ($(origin TYPE)/$(origin SUMMARY),environment/environment)
$(error change: TYPE and SUMMARY are read from the environment, both of them, as in: TYPE=housekeeping SUMMARY="what changed" make change)
endif
endif
	@set -e; \
	 test -n "$$TYPE" && test -n "$$SUMMARY" || { \
	   echo "change: TYPE= and SUMMARY= are given together, or neither."; exit 1; }; \
	 test "$$(printf '%s' "$$SUMMARY" | wc -l)" -eq 0 || { \
	   echo "change: the summary is one line, and this one has a newline in it."; \
	   exit 1; }; \
	 case "$$TYPE" in \
	   major|minor|patch|upgrading|housekeeping) ;; \
	   *) echo "change: '$$TYPE' is not a change type this repository has."; \
	      echo "change: one of: major, minor, patch, upgrading, housekeeping."; \
	      exit 1 ;; \
	 esac; \
	 slug="$$(printf '%s' "$$SUMMARY" | LC_ALL=C tr 'A-Z' 'a-z' \
	   | LC_ALL=C sed -e 's/[[:space:]-]/_/g' -e 's/[^a-z0-9_]//g' -e 's/__*/_/g')"; \
	 case "$$slug" in *[!_]*) ;; \
	   *) echo "change: the summary has nothing to name the file after."; \
	      exit 1 ;; \
	 esac; \
	 file=".changeset/$$slug.md"; \
	 test ! -e "$$file" || { \
	   echo "change: $$file already exists."; exit 1; }; \
	 printf -- '---\ndefault: %s\n---\n\n### %s\n\n%s\n' "$$TYPE" "$$SUMMARY" \
	   "Describe the changed behavior, relevant limits, and required action in one or two sentences." \
	   > "$$file"; \
	 echo "$$file"
endif

# The map module in web/src/ui/file-icons/ names the subset; this copies it out
# of the pinned material-icon-theme package so the SVGs are checked in and the
# bundle builds offline. A unit test fails when the two drift.
icons: ## Regenerate the checked-in file-icon SVGs from the icon map
	cd web && node scripts/icons.mjs

# The pinned Nerd Font release named in the script is the source; this fetches
# it, verifies the checksums, and rewrites the woff2 faces and licences the
# stylesheet points at. Network on purpose: it runs when the pin moves, not on
# every build, and a unit test fails when the stylesheet and the files drift.
fonts: ## Regenerate the checked-in fonts from the pinned releases
	cd web && node scripts/fonts.mjs

golden: ## Regenerate golden files after an intentional change
	UPDATE_GOLDEN=1 go test ./protocol/... ./tunnel/... ./daemon/pty/...
	UPDATE_GOLDEN=1 go test ./daemon/sandbox/vm -run 'TestGuestSSHD.*Golden'

clean: ## Remove build artifacts
	rm -rf bin dist web/dist app/build app/out
