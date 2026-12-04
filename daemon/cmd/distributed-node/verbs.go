package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandboxcap"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
	"github.com/SvenAndBits/distributed-sbx/v2/logging"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// sandboxProbe is the capability question, asked the way the serving daemon
// asks it: the build tag this binary was compiled with, the runtime and the
// guest filesystem image this process would use, and the FFI path this process
// actually has. One function rather than two constructions, so the verb below
// cannot answer differently from the health poll — which would make it a check
// of nothing.
//
// Both artifacts are resolved here, on every poll, rather than once at start: a
// package can be removed under a running daemon, and the report is supposed to
// be true when it is read. Resolution is a handful of stats.
func sandboxProbe() sandboxcap.Probe {
	image, err := vm.LocateGuestImage()
	imageTrouble := ""
	if err != nil {
		imageTrouble = err.Error()
	}

	rt, runtimeTrouble := sandboxRuntime()

	// The FFI this process would actually load. The environment wins when it
	// names one — a unit, a node.env or a developer's shell — and the located
	// runtime's own is the answer when nobody said, which is what
	// newSandboxManager puts in the environment before the first VM anyway.
	// Composed the same way in both places so the report cannot describe a node
	// other than this one.
	ffi := os.Getenv(setup.FFIPathEnv)
	if ffi == "" {
		ffi = rt.FFI
	}

	return sandboxcap.Probe{
		Compiled:          sandboxCompiled,
		FFIPath:           ffi,
		Runtime:           rt,
		RuntimeTrouble:    runtimeTrouble,
		GuestImage:        image,
		GuestImageTrouble: imageTrouble,
	}
}

// sandboxRuntime is the fork runtime tree this node would boot topics with, or
// the empty tree and the resolver's own sentence saying where it looked.
//
// Untagged rather than beside newSandboxManager, because both builds need it:
// the tagged one to point its environment at the runtime before the first VM,
// and every build to answer `sandbox-capability` honestly. The untagged node
// never gets that far — it is refused for its build, or for its platform before
// that, long before any of this is read — but the resolution costs nothing and
// the wiring stays in one place.
func sandboxRuntime() (setup.Located, string) {
	rt, err := setup.LocateRuntime()
	if err != nil {
		return setup.Located{}, err.Error()
	}
	return rt, ""
}

// sandboxCapable is whether this node boots sandboxed topics: a build carrying
// the SDK, and the runtime at the pinned commit on this machine — the
// condition newSandboxManager turns sandbox support on with.
func sandboxCapable() bool {
	if !sandboxCompiled {
		return false
	}
	rt, trouble := sandboxRuntime()
	return trouble == "" && rt.Commit == setup.MicrosandboxForkRef
}

// nodeEnviron is the environment the node hands its terminals:
// base with RuntimeHomeEnv set to runtimeHome, or removed when it is empty. An
// inherited value would point a terminal's msb at another runtime's home
// than the one this node's VMs live in.
func nodeEnviron(base []string, runtimeHome string) []string {
	env := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if name, _, _ := strings.Cut(entry, "="); name != setup.RuntimeHomeEnv {
			env = append(env, entry)
		}
	}
	if runtimeHome != "" {
		env = append(env, setup.RuntimeHomeEnv+"="+runtimeHome)
	}
	return env
}

// The command tree this binary answers.
//
// Every verb takes different flags from the daemon and from the others, which
// is what a command tree is for: cobra owns the parsing, the usage text and
// `help <verb>`, and each RunE below is the seam a test calls.
//
// Flags are `--flag`. pflag reads a single dash as a cluster of shorthands, so
// `-hub` is `-h -u -b` and not the hub — there is no single-dash long form here
// and nothing accepts one. No shorthands are declared either, including for
// `--version`, which cobra would otherwise give a `-v` nobody chose.
//
// Running the daemon is `serve` rather than the bare binary. The root prints
// help, so every path through this command is a named one.
func newRoot(stdout, stderr io.Writer, stdin io.Reader) *cobra.Command {
	return newRootWithOutput(&output{stdout: stdout}, stderr, stdin)
}

func newRootWithOutput(out *output, stderr io.Writer, stdin io.Reader) *cobra.Command {
	var showVersion bool
	root := &cobra.Command{
		Use:   "distributed-node",
		Short: "The distributed-sbx node daemon",
		Long: "The distributed-sbx node daemon. It owns topic sandboxes and their terminals,\n" +
			"and exposes them over HTTP.",

		// The error is returned to main, which prints it once with the binary's
		// name in front. Usage belongs to `--help` rather than to the tail of a
		// failure: a hub that could not be reached is not a syntax mistake, and
		// printing the whole command tree at one is noise over the sentence that
		// says what went wrong.
		SilenceUsage:  true,
		SilenceErrors: true,

		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if showVersion {
				if out.json {
					return out.write(struct {
						Version string `json:"version"`
					}{Version: version})
				}
				_, err := fmt.Fprintln(out.stdout, version)
				if err != nil {
					return fmt.Errorf("write output: %w", err)
				}
				return nil
			}
			return cmd.Help()
		},
	}
	root.Flags().BoolVar(&showVersion, "version", false, "print version and exit")
	root.SetIn(stdin)
	root.PersistentFlags().BoolVar(&out.json, "json", false, "print one JSON result on stdout")

	root.AddCommand(
		newServeCommand(out),
		newResetCommand(out, newSandboxReaper, setup.Host{}),
		newEnrollCommand(out, stderr, stdin),
		newSetupCommand(out),
		newSandboxCapabilityCommand(out),
		newStatsCommand(out),
		newClaudeKeychainCommand(out, claudecredentials.Keychain{}),
		newRelayProxyCommand(out.stdout),
	)

	// The wrapper verb, present only in a sandbox-enabled build.
	root.AddCommand(sandboxCommands()...)
	seed := opencodeSeedCommand()
	seed.SetIn(stdin)
	seed.SetOut(out.stdout)
	root.AddCommand(seed)

	return root
}

// newSandboxCapabilityCommand prints what this node would answer a hub asking
// whether it can sandbox a topic, without starting a daemon or booting a VM.
// It does spawn one thing — the packaged runtime, to print its version — which
// is how a runtime that cannot be started is caught here rather than at the
// first topic; see daemon/sandboxcap.
//
// It exists because the answer is otherwise only visible from the hub, through
// a node that is already enrolled and serving — which is far too late to find
// out that the package installed is the untagged build, or that the unit does
// not name the FFI. An operator runs this after installing; CI runs it against
// the packaged binary, which is the only check that the artifact on the release
// page is the one that can sandbox anything.
//
// It exits 0 whatever it finds. Unsupported and unhealthy are answers, not
// failures — the node still enrolls and reports them to the hub, and a verb
// that failed on that would be saying otherwise.
func newSandboxCapabilityCommand(out *output) *cobra.Command {
	return jsonCommand(&cobra.Command{
		Use:   "sandbox-capability",
		Short: "Say whether this node could sandbox a topic, and why not",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			report := sandboxProbe().Report()
			if out.json {
				return out.write(report)
			}

			if _, err := fmt.Fprintf(out.stdout, "supported: %t\nhealthy:   %t\nreason:    %s\n",
				report.Supported, report.Healthy, orNone(report.Reason)); err != nil {
				return fmt.Errorf("printing the sandbox capability: %w", err)
			}

			return nil
		},
	})
}

// newStatsCommand prints one reading of this machine — every process, every
// listening TCP socket, and what the machine has to run them with — as a single
// JSON document.
//
// Hidden, because nobody types it:
// it is how the node reads a *sandboxed* topic's VM. Inside the guest there is
// no daemon and no API, only this binary on the image, so the node runs this
// verb over the guest shell and parses what comes back. It is hidden rather
// than documented because it is an internal entry point on a machine an
// operator does not log in to, and a verb in `--help` is a promise to whoever
// reads it.
//
// It is the whole machine it runs on. Deciding which of those processes belong
// to a topic is the caller's, and in the guest the answer is all of them.
func newStatsCommand(out *output) *cobra.Command {
	var dockerSocket string
	cmd := noJSONCommand(&cobra.Command{
		Use:    "stats",
		Hidden: true,
		Short:  "Print this machine's processes and listening ports as JSON (internal)",
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			snap, err := stats.Sample(cmd.Context())
			if err != nil {
				return err //nolint:wrapcheck // already a finished sentence about what could not be read
			}

			// Every pid, because this is the guest's answer about its own whole
			// machine: there is no tree to narrow to inside a topic's VM.
			ports, err := stats.Ports(cmd.Context(), stats.PIDs(snap))
			if err != nil {
				return err //nolint:wrapcheck // as above
			}
			snap.Ports = ports
			hideNodeGuestListeners(&snap)

			switch err := stats.NameContainers(cmd.Context(), &snap, dockerSocket, stats.DockerTimeout); {
			case errors.Is(err, stats.ErrDockerUnanswered):
				// Defends the rest of the sample: cpu, memory and processes are
				// not Docker's to lose, so the ports go without container names.
				// The node reads stdout alone on success; stderr is for whoever
				// runs the verb by hand.
				fmt.Fprintf(cmd.ErrOrStderr(), "distributed-node stats: %v\n", err) //nolint:errcheck // nothing to do if stderr is gone
			case err != nil:
				return err //nolint:wrapcheck // already names Docker and what went wrong
			}

			return out.write(snap)
		},
	})
	// A flag so a test can stand in an engine of its own; the guest's is the
	// default and the node never passes it.
	cmd.Flags().StringVar(&dockerSocket, "docker-socket", stats.DockerSocket, "The Docker engine's socket")

	return cmd
}

// orNone is the empty reason, printed. Healthy has no reason and a blank line
// after a label reads as a missing value rather than an absent one.
func orNone(reason string) string {
	if reason == "" {
		return "none"
	}

	return reason
}

// newServeCommand runs the daemon. Every flag can also be given in the
// environment, because a packaged node is configured by an `EnvironmentFile`
// its unit reads — or, under Homebrew, by the --env-file its service passes —
// and overriding `ExecStart` to pass one flag is more than an operator should
// have to know.
func newServeCommand(out *output) *cobra.Command {
	var (
		opts       options
		checkout   string
		cols, rows uint
		id, token  string
		logLevel   string
		// The SBX-17 bounds, as strings so a malformed environment value is
		// refused loudly at startup rather than quietly replaced by a default.
		sandboxMaxVMs, sandboxIdleHours string
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the node daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := logging.Setup(logLevel); err != nil {
				return err //nolint:wrapcheck // already a finished sentence about the flag
			}
			opts.id = orRandom(id, "nod")
			opts.token = orRandom(token, "tok")
			opts.cols, opts.rows = uint16(cols), uint16(rows)
			opts.checkout = strings.Fields(checkout)

			maxVMs, err := strconv.Atoi(sandboxMaxVMs)
			if err != nil || maxVMs < 0 {
				return fmt.Errorf("--sandbox-max-vms: %q is not a whole number of VMs", sandboxMaxVMs)
			}
			opts.sandboxMaxVMs = maxVMs
			idleHours, err := strconv.ParseFloat(sandboxIdleHours, 64)
			// ParseFloat accepts NaN and Inf spellings, and neither is a
			// number of hours a threshold can be.
			if err != nil || idleHours < 0 || math.IsNaN(idleHours) || math.IsInf(idleHours, 0) {
				return fmt.Errorf("--sandbox-idle-hours: %q is not a number of hours", sandboxIdleHours)
			}
			opts.sandboxIdle = time.Duration(idleHours * float64(time.Hour))

			return serve(cmd.Context(), opts, out)
		},
	}

	f := cmd.Flags()
	// 29777 for the reason the hub's default is 29300, where the choice is
	// argued in full: 7777 is a port a dev server will take, and anything above
	// 32768 is a port the Linux kernel will hand an outbound socket.
	f.StringVar(&opts.addr, "addr", env("DISTRIBUTED_ADDR", "127.0.0.1:29777"),
		"address to serve the node API on")
	f.BoolVar(&opts.guestListener, "guest-listener", false,
		"serve the guest routes on a second loopback listener; always on with sandbox support")
	f.StringVar(&id, "id", "", "node id; generated if empty")
	f.StringVar(&token, "token", "", "bearer token clients must present; generated if empty")
	f.StringVar(&opts.credentials, "credentials",
		env("DISTRIBUTED_CREDENTIALS", defaultCredentialsPath()),
		"path to this node's durable Hub credential")
	f.UintVar(&cols, "cols", 120, "initial terminal width")
	f.UintVar(&rows, "rows", 40, "initial terminal height")
	f.StringVar(&opts.hub, "hub", os.Getenv("DISTRIBUTED_HUB"),
		"hub enrollment endpoint, e.g. wss://hub.example/enroll; unclaimed if empty")
	f.StringVar(&opts.enrollToken, "enroll-token", os.Getenv("DISTRIBUTED_ENROLL_TOKEN"),
		"enrollment token, used until the hub issues a credential")
	f.StringVar(&opts.name, "name", env("DISTRIBUTED_NAME", hostname()),
		"how this node calls itself to the hub")
	f.StringVar(&opts.projectDir, "project-dir", os.Getenv("DISTRIBUTED_PROJECT_DIR"),
		"where checked-out repositories live; this daemon will not start without one")
	f.StringVar(&opts.dataDir, "data-dir", os.Getenv(setup.DataDirEnv),
		"existing absolute directory the node keeps sandbox data under; ~/.distributed/data, created, if empty")
	f.StringVar(&checkout, "checkout", env("DISTRIBUTED_CHECKOUT", defaultCheckout),
		"command that fetches a repository; the repository and its directory are appended; GH_HOST is set to the hub's GitHub host")
	f.StringVar(&sandboxMaxVMs, "sandbox-max-vms", env("DISTRIBUTED_SANDBOX_MAX_VMS", "4"),
		"most concurrently running sandbox VMs; starts beyond it are refused; 0 is unlimited")
	f.StringVar(&sandboxIdleHours, "sandbox-idle-hours", env("DISTRIBUTED_SANDBOX_IDLE_HOURS", "2"),
		"hours a running sandbox VM with no live terminals waits before it stops and snapshots; 0 never stops")
	f.StringVar(&logLevel, "log-level", env("DISTRIBUTED_LOG", "info"),
		"how much to log: debug, info, warn or error")
	// Read before this tree is built, by setup.LoadServeEnv; declared here so
	// the parse accepts it and `serve --help` says what it is.
	f.String(setup.EnvFileFlag, "",
		"file of NAME=value settings the flags above default from; the environment and the flags win over it")

	return jsonCommand(cmd)
}

// newResetCommand throws this node's identity away and reaps what it left on
// the machine.
//
// It deletes the Hub credential first and then sweeps this machine's sandboxes:
// every sandbox and snapshot under the node's two resource prefixes goes, and a
// topic's volumes go with its sandbox, because the runtime keeps a sandbox's
// disk under it. The credential goes first on purpose — an operator whose
// runtime is broken must still be able to take this node's identity away — so a
// failed sweep is reported after an identity that is already gone, naming what
// is still on the machine.
//
// The three ways it can end, and the difference between them is the whole
// contract an operator reads:
//
//   - It swept. Each identity it removed is named, or "no sandbox resources on
//     this machine" when the runtime held none, or "no sandbox runtime home at
//     <path>: nothing to reap" when the runtime home is not there.
//   - It never could have. A node built without the sandbox SDK never created a
//     sandbox, and says so about the build.
//   - It could not tell. A sandbox-capable node whose runtime is not on this
//     machine, or is at a commit its own FFI does not match, exits non-zero
//     naming that runtime. It does not report an empty machine: the VMs are
//     still there, and this is the sentence that sends the operator to fix the
//     runtime and reset again.
//
// Under --json the last two of those are the interesting ones, because the
// credential is deleted before either can happen. A reset that swept prints its
// result with `reaped: true`; one that took the identity away and then could not
// sweep prints the same document with `deleted: true`, `reaped: false` and the
// refusal in `error`, and exits non-zero — so a script learns the node is
// de-enrolled and its sandboxes are not, rather than reading a bare error and
// having to guess which half ran. A reset that found no credential to delete
// prints it too, with `deleted: false`: it still went on to sweep, and a failed
// sweep there is the same half-done machine. Only a reset that never got past
// the credential — none named, or one that would not go — prints the plain
// error document every other verb prints.
//
// newReaper is the machine's reaper, handed in rather than reached for. Its one
// production value is newSandboxReaper; naming it here is the same move reset
// itself makes one level down, and for the same reason — building a reaper
// touches this machine, and the failure that follows is half of what this verb
// has to report.
func newResetCommand(out *output, newReaper reaperFor, host setup.Host) *cobra.Command {
	var credentials, dataDir, service string

	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Delete this node's Hub credential and reap its sandboxes",
		Long: "Deletes this node's Hub credential and removes every sandbox, snapshot and " +
			"volume this node left on this machine. Stop the daemon first.",

		// A path after the word is the natural mistake — every example of this
		// command is written without one — and taking it silently would delete
		// the default state while the operator watched a path they named go
		// untouched.
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unexpected arguments: %v (the credential file is named with --credentials)",
					args)
			}

			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			target, err := resetTargetFor(cmd.Context(), host, setup.Scope(service), dataDir,
				credentials, cmd.Flags().Changed("credentials"))
			if err != nil {
				return err
			}
			if target.owner != nil {
				if err := becomeOwner(target.owner); err != nil {
					return err
				}
			}
			result, err := reset(cmd.Context(), target.credentials, target.root, newReaper, out.human())
			if !out.json {
				return err
			}
			// A failure that changed nothing on this machine is an ordinary
			// error, and run() renders it as one. A failure that already took
			// the identity away is not: the result goes out first, so a
			// scripted caller learns the node is de-enrolled and its sandboxes
			// are not, and the error still sets the exit code.
			if result == (resetResult{}) {
				return err
			}
			// Both errors, not the encoder's alone: the refusal that ended
			// the reset is what the operator has to read, and an encode that
			// failed must not be what replaces it on stderr.
			if writeErr := out.write(result); writeErr != nil {
				return errors.Join(err, writeErr)
			}
			return err
		},
	}

	cmd.Flags().StringVar(&credentials, "credentials", "",
		"the credential file to delete; if not given, the configured daemon's own, or with --data-dir "+
			"and no --service, $DISTRIBUTED_CREDENTIALS or ~/.distributed/credentials.json")
	cmd.Flags().StringVar(&dataDir, "data-dir", "",
		"the node's data root, whose runtime home is swept; the configured daemon's own if empty")
	cmd.Flags().StringVar(&service, "service", "",
		"which installed daemon's data root to sweep: system or user")

	return jsonCommand(cmd)
}

// newEnrollCommand introduces this machine to a hub.
func newEnrollCommand(out *output, stderr io.Writer, stdin io.Reader) *cobra.Command {
	var (
		opts    enrollOptions
		service string
	)

	cmd := &cobra.Command{
		Use:   "enroll",
		Short: "Introduce this machine to a hub",
		Long: "Introduces this machine to a hub and restarts the daemon.\n" +
			"Binds nothing, so it works whatever is already running here.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.service = setup.Scope(service)

			result, err := enroll(cmd.Context(), opts, setup.Host{}, loopbackHubs,
				out.human(), stderr, stdin)
			if err != nil || !out.json {
				return err
			}
			return out.write(result)
		},
	}

	f := cmd.Flags()
	// No environment defaults on hub and project-dir. They are the daemon's
	// settings, and the daemon's copy of them lives in its own environment file
	// — which is not this shell's, and under `sudo` never was. See ambient.
	f.StringVar(&opts.hub, "hub", "",
		"the hub's enrollment endpoint; a hub on this machine is found without one")
	f.StringVar(&opts.token, "enroll-token", os.Getenv("DISTRIBUTED_ENROLL_TOKEN"),
		"a token from the hub's Nodes screen")
	f.StringVar(&opts.name, "name", "",
		"what this node calls itself to the hub; the hostname if empty")
	f.StringVar(&opts.projectDir, "project-dir", "",
		"where checked-out repositories live on this machine; required")
	// No default here: the service scope decides which daemon user's home owns
	// the credential when the operator does not name an explicit path.
	f.StringVar(&opts.credentials, "credentials", "",
		"path to this node's credential; defaults to the configured daemon's own")
	f.StringVar(&service, "service", "",
		"which installed daemon to configure: system or user")
	f.BoolVar(&opts.newIdentity, "new-identity", false,
		"enrol as a new node rather than reconnecting as the one this machine already is")
	f.BoolVar(&opts.noRestart, "no-restart", false,
		"write the configuration and leave the daemon alone")

	return jsonCommand(cmd)
}

// newSetupCommand writes this machine's configuration and starts the daemon.
func newSetupCommand(out *output) *cobra.Command {
	var hub, name, projectDir, dataDir, addr, credentials, service string

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Configure this machine and start the daemon",
		Long: "Writes what was given into this machine's node.env, then enables and\n" +
			"starts the unit. Enrol it with `distributed-node enroll`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Only what was actually given. A flag left alone means "leave that
			// setting as it is", which is what makes this safe to run twice —
			// the second run changing one thing must not blank the four the
			// first one set.
			settings := map[string]string{}
			for key, value := range map[string]string{
				"DISTRIBUTED_HUB":         hub,
				"DISTRIBUTED_NAME":        name,
				"DISTRIBUTED_PROJECT_DIR": projectDir,
				setup.DataDirEnv:          dataDir,
				"DISTRIBUTED_ADDR":        addr,
				"DISTRIBUTED_CREDENTIALS": credentials,
			} {
				if value != "" {
					settings[key] = value
				}
			}

			result, err := setupNode(cmd.Context(), setup.Scope(service), settings,
				setup.Host{}, sandboxCapable(), out.human())
			if err != nil || !out.json {
				return err
			}
			return out.write(result)
		},
	}

	f := cmd.Flags()
	f.StringVar(&hub, "hub", "", "the hub's enrollment endpoint, e.g. wss://hub.example/enroll")
	f.StringVar(&name, "name", "",
		"what this node calls itself to the hub; the hostname if empty")
	f.StringVar(&projectDir, "project-dir", "", "where checked-out repositories live; required")
	f.StringVar(&dataDir, "data-dir", "",
		"absolute directory the node keeps sandbox data under; ~/.distributed/data if never set")
	f.StringVar(&addr, "addr", "", "address to serve the node API on")
	f.StringVar(&credentials, "credentials", "", "path to this node's durable Hub credential")
	f.StringVar(&service, "service", "", "which installed daemon to configure: system or user")

	return jsonCommand(cmd)
}
