package protocol_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// goldenDir holds canonical JSON encodings of every protocol type. The Go side
// writes them; the hub's test suite reads the same files and validates them
// against the TypeScript mirror. Run `make golden` after an intentional
// protocol change, and commit the result alongside the TypeScript change.
const goldenDir = "../testdata/protocol"

var update = os.Getenv("UPDATE_GOLDEN") == "1"

func goldens() map[string]any {
	at := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	storageSettings := protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{RootBytes: 8 << 30, WorkingBytes: 32 << 30, VolumeBytes: 8 << 30}}
	effective := &protocol.EffectiveSandboxConfig{YAML: []byte("network:\n  allow:\n    - api.example.com\n"), RuntimeConfigHash: "v1:runtime", FileHash: "sha256:file", HubGeneration: 1758800000123, HubAllow: []string{"api.example.com"}}
	allocated := int64(4096)
	project := protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example", Namespace: "acme/payments-api"}
	storageObservation := &protocol.SandboxStorageObservation{
		WorkingSeed: &protocol.SandboxWorkingSeed{GoldenID: "golden-01", Reason: ""},
		At:          at,
		Root:        protocol.SandboxDiskObservation{Identity: protocol.TopicResourceIdentity("tpc_01HZ", 2), Unavailable: "guest stopped"},
		Working:     protocol.SandboxDiskObservation{Identity: protocol.DockerWorkingResourceIdentity("tpc_01HZ", 2), HostAllocatedBytes: &allocated, MeasuredAt: &at},
		Volumes:     protocol.SandboxDiskObservation{Identity: protocol.DockerVolumeResourceIdentity("tpc_01HZ", 1), HostAllocatedBytes: &allocated, MeasuredAt: &at},
		Docker:      &protocol.SandboxDockerObservation{Applied: storageSettings, Health: "stopped", At: at, Reason: "service stopped"},
	}

	return map[string]any{
		"file-details-image":    protocol.FileDetails{Kind: protocol.FileKindImage, Status: protocol.FileDetailsReady, Format: "jpeg", MIMEType: "image/jpeg", Image: &protocol.FileImageDetails{Width: 640, Height: 480, ColorModel: "YCbCr", BitDepth: 8, EXIF: &protocol.FileEXIF{Make: "Camera maker", Model: "Camera model", LensModel: "Lens", Software: "Encoder", DateTime: "2026:11:09 12:00:00", Orientation: 6, ExposureTime: 0.01, FNumber: 2.8, ISO: 100, FocalLength: 50, Latitude: new(0.0), Longitude: new(-0.5)}}},
		"file-details-audio":    protocol.FileDetails{Kind: protocol.FileKindAudio, Status: protocol.FileDetailsReady, Format: "flac", MIMEType: "audio/flac", Media: &protocol.FileMediaDetails{Duration: 12.5, BitRate: 128000, Streams: []protocol.FileMediaStream{{Kind: protocol.FileKindAudio, Codec: "flac", Duration: 12.5, BitRate: 128000, SampleRate: 48000, Channels: 2, BitDepth: 24}}}},
		"file-details-video":    protocol.FileDetails{Kind: protocol.FileKindVideo, Status: protocol.FileDetailsReady, Format: "webm", MIMEType: "video/webm", Media: &protocol.FileMediaDetails{Duration: 20, Streams: []protocol.FileMediaStream{{Kind: protocol.FileKindVideo, Codec: "vp9", Width: 1920, Height: 1080, FrameRate: 29.97}}}},
		"file-details-archive":  protocol.FileDetails{Kind: protocol.FileKindArchive, Status: protocol.FileDetailsReady, Format: "zip", MIMEType: "application/zip", Archive: &protocol.FileArchiveDetails{Entries: []protocol.FileArchiveEntry{{Name: "empty/", Directory: true, Mode: "drwxr-xr-x"}, {Name: "hello.txt", Size: 40, CompressedSize: new(int64(20)), ModifiedAt: &at, Mode: "-rw-r--r--"}}, TotalSize: 40, CompressedSize: new(int64(20))}},
		"file-details-document": protocol.FileDetails{Kind: protocol.FileKindDocument, Status: protocol.FileDetailsReady, Format: "pdf", MIMEType: "application/pdf", Document: &protocol.FileDocumentDetails{Version: "1.7"}},
		"file-details-over-cap": protocol.FileDetails{Kind: protocol.FileKindImage, Status: protocol.FileDetailsOverCap, Format: "png", MIMEType: "image/png", CapBytes: 32 << 20},
		"file-details-other":    protocol.FileDetails{Kind: protocol.FileKindOther, Status: protocol.FileDetailsReady},
		"node-file-details":     protocol.NodeFileDetails{Size: 67108864, Details: protocol.FileDetails{Kind: protocol.FileKindVideo, Status: protocol.FileDetailsReady, Format: "webm"}},
		"golden-check":          protocol.GoldenCheck{Project: project, ProjectID: 7, RepositorySource: &protocol.RepositorySource{HTTPSCloneURL: "https://enterprise.example/acme/payments-api.git"}, Dir: "/work/payments-api", HubLayerYAML: []byte("docker:\n  cache:\n    images: [postgres:16]\n"), WorkingBytes: 32 << 30, GuestRegistries: []string{"registry.example"}, Image: protocol.GoldenImage{Digest: "sha256:cached", DeclaredImage: "registry.example/vm:stable", ImageTag: "2.1.0"}, Action: "check"},
		"docker-cache-report":   protocol.DockerCacheReport{Project: 7, Node: "node-1", GoldenID: "golden-1", Refs: []string{"postgres:16"}, BuiltAt: &at, SizeBytes: 32 << 20, AllocatedBytes: 8 << 20, State: "current", Skipped: []string{}},
		"repository-source":     protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"},
		"ssh-endpoint":          protocol.SSHEndpoint{Host: "ssh.enterprise.example", User: "deploy", Port: 2222},
		"topic": protocol.Topic{
			ID:        "tpc_01HZ",
			Name:      "reverse tunnel",
			Repo:      "acme/payments-api",
			Dir:       "/home/operator/projects/payments-api",
			CreatedAt: at,
		},
		"terminal": protocol.Terminal{
			ID:        "trm_01HZ",
			TopicID:   "tpc_01HZ",
			Title:     "operator@beefy-vm:~/projects/payments-api",
			CreatedAt: at,
		},
		"terminal-open-command": protocol.TerminalOpenCommand{
			TopicID:  "tpc_01HZ",
			GuestEnv: map[string]string{"SSL_CERT_FILE": "/etc/ssl/distributed/relay-ca.pem"},
			Shells: protocol.ShellList{Entries: []protocol.ShellEntry{
				{Kind: protocol.ShellCustom, Enabled: true, Paths: []string{"/opt/homebrew/bin/nu", "/usr/bin/nu"}, Args: []string{"--login"}},
				{Kind: protocol.ShellFish, Enabled: true},
				{Kind: protocol.ShellZsh, Enabled: false},
				{Kind: protocol.ShellBash, Enabled: true},
				{Kind: protocol.ShellNu, Enabled: false},
				{Kind: protocol.ShellSh, Enabled: true},
			}},
		},
		"terminal-creation-result": protocol.TerminalCreationResult{
			ID: "trm_01HZ", TopicID: "tpc_01HZ", CreatedAt: at,
			Launch: protocol.TerminalLaunch{
				Shell: protocol.ShellCommand{Executable: "/bin/zsh", Args: []string{"-l"}},
				Path:  "/usr/local/bin:/usr/bin:/bin",
			},
		},
		"browser-report": protocol.BrowserReport{
			TopicID: "tpc_01HZ",
			Request: protocol.BrowserRequest{ID: "0123456789abcdef0123456789abcdef", URL: "https://example.com/login?state=abc"},
		},
		"notice": protocol.Notice{
			TopicID: "tpc_01J0", Source: "ssh-agent", Key: "unavailable",
			Title: "Sandbox SSH agent unavailable", Detail: "the agent socket is gone", At: at,
		},
		"topic-denials": protocol.TopicDenials{
			TopicID: "tpc_01J0",
			Saturation: &protocol.DenialSaturation{
				Count: 37, LastSeen: at,
			},
			Hosts: []protocol.DeniedHost{
				{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "203.0.113.4", Port: "443", Hostname: "api.example.com", Count: 20, LastSeen: at},
				{Direction: "egress", Protocol: "udp", PeerKind: "address", Peer: "1.1.1.1", Port: "53", Count: 3, LastSeen: at},
			},
		},
		"topic-provenance": protocol.TopicProvenance{
			RuntimeConfigHash: "v1:runtime",
			TopicID:           "tpc_01J0",
			HostCommit:        "b1f43ac2e58a2f4a90b3f6a4c8a2f9d3e1c0b5a6",
		},
		"sandbox-file":             protocol.SandboxFile{Present: true, Bytes: []byte("network:\n  allow:\n    - api.example.com\n"), HeadCommit: "b1f43ac2e58a2f4a90b3f6a4c8a2f9d3e1c0b5a6", LocallyModified: true},
		"effective-sandbox-config": protocol.EffectiveSandboxConfig{YAML: effective.YAML, RuntimeConfigHash: effective.RuntimeConfigHash, FileHash: effective.FileHash, HubGeneration: effective.HubGeneration, HubAllow: effective.HubAllow, Dockerfile: &protocol.SandboxDockerfile{Path: "build/Recipe", Bytes: []byte("FROM alpine\n")}},
		"topic-network-applied": protocol.TopicNetworkApplied{
			TopicID:               "tpc_01J0",
			EnvironmentGeneration: 7,
			Generation:            4,
			AppliedAt:             at,
			Allow:                 []string{"api.example.com", "uploads.example.com:8443"},
			FleetAllow:            []string{"[2001:db8::2]:2222", "10.20.30.40:22"},
		},
		"topic-reset-command": protocol.TopicResetCommand{
			Project:                project,
			TopicID:                "tpc_01J0",
			Generation:             4,
			Mode:                   "hard",
			Dir:                    "/srv/work/payments-api",
			EffectiveSandboxConfig: effective,
			ImageTag:               "2.1.0",
			MCP:                    true,
			ClaudeDesktop:          true,
			Cleanup: protocol.TopicResources{
				Terminals: []string{"trm_01J0"}, VMs: []string{"distributed-topic-tpc_01J0-g3"},
				Snapshots: []string{"distributed-topic-tpc_01J0-g3"}, Prepared: []string{"tpc_01J0-g3"},
				Output: []string{"tpc_01J0-g3"}, Signing: []string{"tpc_01J0-g3"},
				Sentinels: []string{"tpc_01J0-g3"}, Minted: []string{"tpc_01J0-g3"},
			},
		},
		"inventory": protocol.Inventory{
			GitLabCheckout:         protocol.CheckoutTool{Command: "glab repo clone", Present: true},
			Checkout:               protocol.CheckoutTool{Command: "gh repo clone", Present: true},
			SandboxLogRoot:         "/home/operator/.distributed/data/logs",
			SandboxDiagnosticsRoot: "/home/operator/.distributed/data/instrumentation",
		},
		"sandbox-diagnostics": protocol.SandboxDiagnostics{
			LogLevel:        protocol.SandboxLogDebug,
			Instrumentation: true,
		},
		"file-list": protocol.FileList{
			Entries: []protocol.FileEntry{{
				Name:    ".envrc",
				Size:    120,
				ModTime: at,
			}, {
				// A directory carrying the strongest status of its subtree.
				Name:    "docs",
				Dir:     true,
				Size:    4096,
				ModTime: at,
				Status:  protocol.FileModified,
			}, {
				Name:    "merge.txt",
				Size:    64,
				ModTime: at,
				Status:  protocol.FileConflicted,
			}, {
				Name:    "notes.md",
				Size:    12,
				ModTime: at,
				Status:  protocol.FileUntracked,
			}, {
				Name:    "schema.sql",
				Size:    900,
				ModTime: at,
				Status:  protocol.FileAdded,
			}, {
				Name:    "latest",
				Dir:     true,
				Size:    9,
				ModTime: at,
				Symlink: true,
			}, {
				Name:    "node_modules",
				Dir:     true,
				Size:    4096,
				ModTime: at,
				Ignored: true,
			}},
			Truncated: true,
		},
		"health": protocol.Health{
			ProjectDir: "/home/operator/projects",
			Writable:   true,
			FreeBytes:  42_000_000_000,
			StartedAt:  at,
			Sandbox: protocol.SandboxCapability{
				Supported: true,
				Reason:    "the sandbox runtime is not on this machine: looked at /usr/lib/distributed/runtime, /usr/bin/runtime",
			},
			SandboxDisk: protocol.SandboxDisk{
				Known:         true,
				SnapshotBytes: 7_000_000_000,
				VolumeBytes:   12_000_000_000,
			},
		},
		"error-response": protocol.ErrorResponse{
			Error: "topic tpc_01HZ: not found",
		},
		"stale-file": protocol.StaleFile{
			Error: `write "/srv/work/notes.md": it is now "1757160000123456789-27": changed since it was read`,
			ETag:  `"1757160000123456789-27"`,
		},
		"enroll-request": protocol.EnrollRequest{
			InstanceID:  "ins_01HZ",
			Name:        "beefy-vm",
			Platform:    "linux/amd64",
			Version:     "0.1.0",
			ProjectDir:  "/home/operator/projects",
			Home:        "/home/operator",
			CanCheckout: true,
			Token:       "tok_4d2f8a",
		},
		"enroll-response": protocol.EnrollResponse{
			NodeID:     "nod_01HZ",
			Credential: "ndc_9f3c1d5a",
		},
		"snapshot-frame": protocol.SnapshotFrame{
			Type: protocol.FrameSnapshot,
			Data: "\x1b[1;1H\x1b[0mready",
			Cols: 120,
			Rows: 40,
		},
		"exit-frame": protocol.ExitFrame{
			Type: protocol.FrameExit,
			Code: 137,
		},
		"resize-frame": protocol.ResizeFrame{
			Type: protocol.FrameResize,
			Cols: 120,
			Rows: 40,
			Data: "",
		},
		// A busy one, because it is the kind with a list in it: the two failure
		// kinds are the same document with a different word and, for one of
		// them, nothing to list.
		"terminal-trouble": protocol.TerminalTrouble{
			Error: "3 process(es) are running in this terminal",
			Kind:  protocol.TerminalBusy,
			Processes: []protocol.TerminalProcess{
				{PID: 41388, PPID: 41302, Command: "pnpm dev"},
				{PID: 41390, PPID: 41388, Command: "node /srv/work/node_modules/.bin/vite --host"},
				{PID: 41470, PPID: 41302, Command: "ssh deploy@hub-1"},
			},
		},
		"topic-lifecycle": protocol.TopicLifecycle{
			TopicID: "tpc_01HZ", State: protocol.LifecycleReady, Generation: 2, Revision: 9,
			Digest: "sha256:5f3a", ImageTag: "2.1.0", BaseVersion: "2.1.0",
			Profile: protocol.ExecutionProfile{Image: "ghcr.io/acme/dev:1", Harnesses: []protocol.Harness{protocol.HarnessClaudeCode}},
			Operation: &protocol.LifecycleOperation{
				ID: "opn_01HZ", Kind: protocol.OperationRecreate, Origin: protocol.LifecycleFailed,
				Status: protocol.OperationSucceeded, Generation: 2,
			},
		},
		"topic-lifecycle-failed": protocol.TopicLifecycle{
			TopicID: "tpc_01HZ", State: protocol.LifecycleFailed, Generation: 1, Revision: 4,
			Profile: protocol.ExecutionProfile{},
			Operation: &protocol.LifecycleOperation{
				ID: "opn_01HZ", Kind: protocol.OperationPrepare, Status: protocol.OperationFailed,
				Generation: 1,
				// The phase the preparation died at, as the node's failure
				// report carries it — the daemon's own phase vocabulary.
				Phase: "cloning",
				Failure: &protocol.LifecycleFailure{
					Category: protocol.FailureInfrastructure, Code: "preparation_failed", Message: "git clone: repository not found",
					Phase: "cloning", Retryable: false, At: at, Generation: 1, ReportSeq: 7,
				},
			},
			// The reconciled evidence, distinct from the operation's own failure
			// on purpose (the mapper prefers the operation's) and coherent with
			// it: the clone died, and what the machine later proves left is a
			// half-made environment the record contradicts.
			Failure: &protocol.LifecycleFailure{
				Category: protocol.FailureInfrastructure, Code: "environment_contradictory",
				Message:   "the machine's evidence contradicts the record",
				Retryable: false, At: at, Generation: 1,
			},
		},
		"topic-create-accepted": protocol.TopicCreateAccepted{
			Topic: protocol.Topic{
				ID: "tpc_01HZ", Name: "reverse tunnel", Repo: "acme/payments-api",
				Dir:       "/home/operator/projects/payments-api",
				CreatedAt: at,
			},
			Lifecycle: protocol.TopicLifecycle{
				TopicID: "tpc_01HZ", State: protocol.LifecyclePreparing, Generation: 1, Revision: 1,
				Profile: protocol.ExecutionProfile{},
				Operation: &protocol.LifecycleOperation{
					ID: "opn_01HZ", Kind: protocol.OperationPrepare,
					Status: protocol.OperationAccepted, Generation: 1,
				},
			},
		},
		"lifecycle-command": protocol.LifecycleCommand{
			Project:        project,
			Source:         &protocol.RepositorySource{SSHCloneURL: "ssh://git@ssh.enterprise.example:2222/acme/payments-api.git", HTTPSCloneURL: "https://enterprise.example/acme/payments-api.git"},
			Revision:       4,
			SandboxStorage: &protocol.SandboxStorageCommand{Settings: storageSettings, WorkingIdentity: protocol.DockerWorkingResourceIdentity("tpc_01HZ", 2), VolumeIdentity: protocol.DockerVolumeResourceIdentity("tpc_01HZ", 1), VolumeIncarnation: 1, VolumeExpected: true, HostReserveBytes: 5 << 30},
			TopicID:        "tpc_01HZ", OperationID: "opn_01HZ", Kind: protocol.OperationRecreate,
			Generation:             2,
			EffectiveSandboxConfig: effective,
			Profile:                protocol.ExecutionProfile{Image: "ghcr.io/acme/dev:1", Harnesses: []protocol.Harness{protocol.HarnessClaudeCode}},
			Relay:                  &protocol.RelayAuthority{Authority: "relay.example.com:31000", Scheme: "https"},
			RelayLeases:            []protocol.RelayLeaseBoot{{Key: "web", Subdomain: "app", Port: 3000, Address: "127.0.0.1"}},
			Repo:                   "acme/payments-api",
			Dir:                    "/home/operator/projects/payments-api",
			ProfileHash:            "b3f1c2e4",
			ImageTag:               "2.1.0",
			MCP:                    true,
			ClaudeDesktop:          true,
			Cleanup: protocol.TopicResources{
				DockerWorking: []string{protocol.DockerWorkingResourceIdentity("tpc_01HZ", 1)},
				Terminals:     []string{"trm_01HZ"}, VMs: []string{"distributed-topic-tpc_01HZ-g1"},
				Snapshots: []string{"distributed-topic-tpc_01HZ-g1"}, Prepared: []string{"tpc_01HZ-g1"},
				Output: []string{"tpc_01HZ-g1"}, Signing: []string{"tpc_01HZ-g1"},
				Sentinels: []string{"tpc_01HZ-g1"}, Minted: []string{"tpc_01HZ-g1"},
			},
		},
		"lifecycle-command-accepted": protocol.LifecycleCommandAccepted{
			TopicID: "tpc_01HZ", OperationID: "opn_01HZ",
		},
		"lifecycle-progress-succeeded": protocol.LifecycleProgressReport{
			SandboxStorage: storageObservation,
			TopicID:        "tpc_01HZ", OperationID: "opn_01HZ", Generation: 2, Daemon: "dmn_01HZ",
			Seq: 4, Status: protocol.OperationSucceeded, Digest: "sha256:5f3a", BaseVersion: "2.1.0",
			Warnings: []string{"PERSONAL_KEY is in this project's secret sources but not in secrets.allow, so it was not injected"},
			Profile:  &protocol.ExecutionProfile{Image: "ghcr.io/acme/dev:1", Harnesses: []protocol.Harness{protocol.HarnessClaudeCode}},
			Cleanup: &protocol.CleanupAck{
				DockerWorking: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, DockerVolumes: protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
				TopicID: "tpc_01HZ", OperationID: "opn_01HZ", Generation: 2, CompletedAt: at,
				Terminals: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, VMs: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
				Snapshots: protocol.CleanupResult{Outcome: protocol.CleanupAbsent}, Prepared: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
				Output: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, Signing: protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
				Sentinels: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, Minted: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
			},
		},
		"lifecycle-progress-report": protocol.LifecycleProgressReport{
			TopicID: "tpc_01HZ", OperationID: "opn_01HZ", Generation: 1, Daemon: "dmn_01HZ",
			Seq: 3, Status: protocol.OperationFailed,
			Failure: &protocol.LifecycleFailure{
				Category: protocol.FailureInfrastructure, Code: "restore_failed", Message: "the snapshot did not restore",
				Retryable: false, At: at, Generation: 1, ReportSeq: 3,
			},
			Retained: protocol.LifecycleStopped,
		},
		"lifecycle-reconcile-report": protocol.LifecycleReconcileReport{
			SandboxStorage: storageObservation,
			TopicID:        "tpc_01HZ", Daemon: "dmn_01J0", Seq: 1, OperationID: "opn_01HZ",
			Outcome: protocol.OperationSucceeded, Digest: "sha256:5f3a",
			Cleanup: &protocol.CleanupAck{
				DockerWorking: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, DockerVolumes: protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
				TopicID: "tpc_01HZ", OperationID: "opn_01HZ", Generation: 2, CompletedAt: at,
				Terminals: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, VMs: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
				Snapshots: protocol.CleanupResult{Outcome: protocol.CleanupAbsent}, Prepared: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
				Output: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, Signing: protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
				Sentinels: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, Minted: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
			},
			Evidence: protocol.LifecycleEvidenceReady, Generation: 2,
		},
		"lifecycle-query": protocol.LifecycleQuery{
			Topics: []protocol.LifecycleTopicQuery{
				{Project: project, TopicID: "tpc_01HZ", EffectiveSandboxConfig: effective, ExpectedBootOperationID: "opn_01HZ"},
				{Project: project, TopicID: "tpc_01J0", Repo: "acme/payments-api", Dir: "/srv/projects/payments-api"},
			},
		},
		"lifecycle-inventory": protocol.LifecycleInventory{
			Reports: []protocol.LifecycleReconcileReport{{
				TopicID: "tpc_01HZ", Daemon: "dmn_01J0", Seq: 1, OperationID: "opn_01HZ",
				Outcome: protocol.OperationSucceeded, Digest: "sha256:5f3a",
				Evidence: protocol.LifecycleEvidenceReady, Generation: 1,
			}},
		},
		"lifecycle-idle-stop-report": protocol.LifecycleIdleStopReport{
			TopicID: "tpc_01HZ", Daemon: "dmn_01HZ", Seq: 12, Generation: 2,
			ObservedOperationID: "opn_01HZ",
		},
		"operation-output-event": protocol.OperationOutputEvent{
			OperationID: "opn_01HZ", Seq: 41, Kind: protocol.OutputLine, Line: "Cloning into 'payments-api'...",
		},
		"operation-output-replace": protocol.OperationOutputEvent{
			OperationID: "opn_01HZ", Seq: 42, Kind: protocol.OutputReplace, Line: "Receiving objects:  40% (812/2030)",
		},
		"operation-output-reset": protocol.OperationOutputEvent{
			OperationID: "opn_01HZ", Kind: protocol.OutputReset, Earliest: 17, HighWater: 97,
		},
		"operation-output-end": protocol.OperationOutputEvent{
			OperationID: "opn_01HZ", Kind: protocol.OutputEnd,
		},
		"cleanup-command": protocol.CleanupCommand{
			TopicID: "tpc_01HZ", OperationID: "clup_01HZ", Generation: 2,
			Resources: protocol.TopicResources{
				DockerWorking: []string{protocol.DockerWorkingResourceIdentity("tpc_01HZ", 2)}, DockerVolumes: []string{protocol.DockerVolumeResourceIdentity("tpc_01HZ", 1)},
				Terminals: []string{"trm_01HZ"},
				VMs:       []string{"tpc_01HZ-g2"},
				Snapshots: []string{"tpc_01HZ-g2-disk"},
				Prepared:  []string{"tpc_01HZ"},
				Output:    []string{"tpc_01HZ.log"},
				Signing:   []string{"tpc_01HZ.key"},
				Sentinels: []string{"tpc_01HZ.anthropic"},
				Minted:    []string{"tpc_01HZ.minted"},
			},
		},
		"project-move-command": protocol.ProjectMoveCommand{Dirs: []string{"/srv/projects/build-runners"}, FromProject: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "Oldco/build-runners"}, ToProject: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "newco/build-runners"}, Source: protocol.RepositorySource{SSHCloneURL: "git@github.com:newco/build-runners.git", HTTPSCloneURL: "https://github.com/newco/build-runners.git"}},
		"project-move-result":  protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveKept},
		"cleanup-ack": protocol.CleanupAck{
			DockerWorking: protocol.CleanupResult{Outcome: protocol.CleanupRemoved}, DockerVolumes: protocol.CleanupResult{Outcome: protocol.CleanupFailed, Code: "busy", Message: "retained disk remains attached", Leftovers: []string{protocol.DockerVolumeResourceIdentity("tpc_01HZ", 1)}},
			TopicID: "tpc_01HZ", OperationID: "clup_01HZ", Generation: 2, CompletedAt: at,
			Terminals: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
			VMs:       protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
			Snapshots: protocol.CleanupResult{
				Outcome: protocol.CleanupFailed, Code: "busy",
				Message: "the runtime still holds the snapshot", Leftovers: []string{"tpc_01HZ-g2-disk"},
			},
			Prepared:  protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
			Output:    protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
			Signing:   protocol.CleanupResult{Outcome: protocol.CleanupAbsent},
			Sentinels: protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
			Minted:    protocol.CleanupResult{Outcome: protocol.CleanupRemoved},
		},
		"topic-stats": protocol.TopicStats{
			At: at, CPU: 12.5,
			Memory: protocol.TopicMemory{Resident: 734003200, Total: 16777216000},
			Processes: []protocol.TopicProcess{{
				PID: 4821, PPID: 4810, CPU: 11.25,
				Resident: 629145600, Elapsed: 1830, Command: "-fish",
			}, {
				PID: 4903, PPID: 4821, CPU: 1.25,
				Resident: 104857600, Elapsed: 42, Command: "node .../vite --host",
			}},
			Ports: []protocol.TopicPort{{
				Port: 5173, Protocol: "tcp", Address: "127.0.0.1",
				PID: 4903, Command: "node .../vite --host",
				Cwd: "web", Container: "frontend",
			}},
		},
		"relay-target": protocol.RelayTarget{
			TopicID: "tpc_01HZ", Port: 5173, Scheme: "http",
			PublicHost: "k7f3q9.proxy.distributed.example",
		},
		"relay-probe-result": protocol.RelayProbeResult{Scheme: "http"},
		"guest-sshd-ensure-command": protocol.GuestSSHDEnsureCommand{
			TopicID:       "tpc_01HZ",
			AuthorizedKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGb2mWZq2P0b0sN1o0wq9mNnqXz9H2q8b1c1v4o1JXqK",
			GuestEnv:      map[string]string{"PUBLIC_URL": "https://app.topic.relay.example:31000"},
		},
		"guest-sshd-access": protocol.GuestSSHDAccess{
			User:     "operator",
			HostKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBk3n8w2f8YtK2c5mZQ1o9Xk1xVb6tqZ8wQ3pQ7rJ2mD"},
		},
		// Not a message anybody sends: the vocabulary both sides draw from. The
		// node reports one of these phases, the app draws a step list of them,
		// and this file is what makes a rename on either side fail on the other.
		"operation-phases": protocol.CoarsePhases(),
	}
}

func TestGoldenFilesMatch(t *testing.T) {
	for name, value := range goldens() {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.MarshalIndent(value, "", "  ")
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			encoded = append(encoded, '\n')

			path := filepath.Join(goldenDir, name+".json")

			if update {
				if err := os.MkdirAll(goldenDir, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(path, encoded, 0o644); err != nil {
					t.Fatalf("write golden: %v", err)
				}
				return
			}

			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden (run with UPDATE_GOLDEN=1 to create): %v", err)
			}

			if string(want) != string(encoded) {
				t.Errorf("golden mismatch for %s\n got: %s\nwant: %s", name, encoded, want)
			}
		})
	}
}

// TestGoldensRoundTrip guards against a golden file that encodes correctly but
// cannot be decoded back into its own type.
func TestGoldensRoundTrip(t *testing.T) {
	for name, value := range goldens() {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			// Decode into a fresh value of the same dynamic type and re-encode;
			// the two encodings must be identical.
			decoded := newOfSameType(value)
			if err := json.Unmarshal(encoded, decoded); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			reencoded, err := json.Marshal(decoded)
			if err != nil {
				t.Fatalf("re-marshal: %v", err)
			}

			if string(encoded) != string(reencoded) {
				t.Errorf("round trip differs\n got: %s\nwant: %s", reencoded, encoded)
			}
		})
	}
}

func newOfSameType(v any) any {
	switch v.(type) {
	case protocol.FileDetails:
		return &protocol.FileDetails{}
	case protocol.NodeFileDetails:
		return &protocol.NodeFileDetails{}
	case protocol.GoldenCheck:
		return new(protocol.GoldenCheck)
	case protocol.DockerCacheReport:
		return new(protocol.DockerCacheReport)
	case protocol.Topic:
		return &protocol.Topic{}
	case protocol.Terminal:
		return &protocol.Terminal{}
	case protocol.TerminalOpenCommand:
		return &protocol.TerminalOpenCommand{}
	case protocol.TerminalCreationResult:
		return &protocol.TerminalCreationResult{}
	case protocol.TerminalTrouble:
		return &protocol.TerminalTrouble{}
	case protocol.ErrorResponse:
		return &protocol.ErrorResponse{}
	case protocol.StaleFile:
		return &protocol.StaleFile{}
	case protocol.EnrollRequest:
		return &protocol.EnrollRequest{}
	case protocol.EnrollResponse:
		return &protocol.EnrollResponse{}
	case protocol.SnapshotFrame:
		return &protocol.SnapshotFrame{}
	case protocol.ExitFrame:
		return &protocol.ExitFrame{}
	case protocol.ResizeFrame:
		return &protocol.ResizeFrame{}
	case protocol.BrowserReport:
		return &protocol.BrowserReport{}
	case protocol.Notice:
		return &protocol.Notice{}
	case protocol.TopicDenials:
		return &protocol.TopicDenials{}
	case protocol.TopicProvenance:
		return &protocol.TopicProvenance{}
	case protocol.EffectiveSandboxConfig:
		return &protocol.EffectiveSandboxConfig{}
	case protocol.SandboxFile:
		return &protocol.SandboxFile{}
	case protocol.TopicNetworkApplied:
		return &protocol.TopicNetworkApplied{}
	case protocol.TopicResetCommand:
		return &protocol.TopicResetCommand{}
	case protocol.OperationPhases:
		return &protocol.OperationPhases{}
	case protocol.Inventory:
		return &protocol.Inventory{}
	case protocol.SandboxDiagnostics:
		return &protocol.SandboxDiagnostics{}
	case protocol.Health:
		return &protocol.Health{}
	case protocol.FileList:
		return &protocol.FileList{}
	case protocol.TopicLifecycle:
		return &protocol.TopicLifecycle{}
	case protocol.TopicCreateAccepted:
		return &protocol.TopicCreateAccepted{}
	case protocol.LifecycleCommand:
		return &protocol.LifecycleCommand{}
	case protocol.LifecycleCommandAccepted:
		return &protocol.LifecycleCommandAccepted{}
	case protocol.LifecycleProgressReport:
		return &protocol.LifecycleProgressReport{}
	case protocol.LifecycleReconcileReport:
		return &protocol.LifecycleReconcileReport{}
	case protocol.LifecycleIdleStopReport:
		return &protocol.LifecycleIdleStopReport{}
	case protocol.LifecycleQuery:
		return &protocol.LifecycleQuery{}
	case protocol.LifecycleInventory:
		return &protocol.LifecycleInventory{}
	case protocol.OperationOutputEvent:
		return &protocol.OperationOutputEvent{}
	case protocol.CleanupCommand:
		return &protocol.CleanupCommand{}
	case protocol.ProjectMoveCommand:
		return &protocol.ProjectMoveCommand{}
	case protocol.RepositorySource:
		return &protocol.RepositorySource{}
	case protocol.SSHEndpoint:
		return &protocol.SSHEndpoint{}
	case protocol.ProjectMoveResult:
		return &protocol.ProjectMoveResult{}
	case protocol.CleanupAck:
		return &protocol.CleanupAck{}
	case protocol.TopicStats:
		return &protocol.TopicStats{}
	case protocol.RelayTarget:
		return &protocol.RelayTarget{}
	case protocol.RelayProbeResult:
		return &protocol.RelayProbeResult{}
	case protocol.GuestSSHDEnsureCommand:
		return &protocol.GuestSSHDEnsureCommand{}
	case protocol.GuestSSHDAccess:
		return &protocol.GuestSSHDAccess{}
	default:
		panic("newOfSameType: unhandled protocol type")
	}
}
