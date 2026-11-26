//go:build (darwin || linux) && claude_native_refresh_proof

package oauthgrant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"golang.org/x/term"
)

const (
	providerProofConsent = "I_AUTHORIZE_EXISTING_CI_ACCOUNT_TOKEN_ROTATION_AND_TWO_MODEL_REQUESTS"
	providerTokenURL     = "https://platform.claude.com/v1/oauth/token"
	// Public client and binary from the published, source-reviewed arm64 2.1.319.
	providerClientID        = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	providerCLISHA256       = "1f53587e92dee8e089fa349188a4cda64fa34ace6e7b0ca2ee278ddaa3cc2ebd"
	providerShutdownTimeout = 5 * time.Second
)

type providerProof struct {
	home, user, cli, work string
	env                   []string
	profile               claudecredentials.Profile
	metadata              providerMetadata
	phase                 string
	credentialAction      bool
}

func (p *providerProof) mark(t *testing.T, phase string) {
	t.Helper()
	p.phase = phase
	t.Log("Phase:", phase)
}

func (p *providerProof) logPartitionChange(t *testing.T, metadata providerMetadata) {
	t.Helper()
	if p.metadata.policy != metadata.policy && !slices.Equal(p.metadata.partitions, metadata.partitions) {
		t.Logf("OS-managed partition membership: phase=%s membership-changed=true before-count=%d after-count=%d", p.phase, len(p.metadata.partitions), len(metadata.partitions))
	}
}

// Build once at a stable path and run directly in the operator's desktop
// terminal. Authorization of a node/helper binary does not authorize this one.
// No existing item, credential file or profile is copied, deleted or restored.
// In particular failure NEVER restores an older, potentially invalidated grant.
func TestNativeClaudeKeychainProviderRefreshProof(t *testing.T) {
	if !providerNativeAvailable {
		t.Fatal("real-provider refresh proof requires macOS, cgo and an authorized Aqua terminal")
	}
	// Caller consent and a genuine local dialog context precede every native read.
	if os.Getenv("DISTRIBUTED_CLAUDE_PROVIDER_PROOF") != providerProofConsent {
		t.Fatal("DISTRIBUTED_CLAUDE_PROVIDER_PROOF must explicitly authorize the existing CI account refresh proof")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) || !diag.DesktopSession(t.Context()) || os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Fatal("run directly from the authorized user's Aqua terminal, not SSH, sudo or a background job")
	}
	if os.Getenv("GODEBUG") != "" || os.Getenv("SSLKEYLOGFILE") != "" {
		t.Fatal("remove inherited network tracing before handling real credentials")
	}
	account, err := user.Current()
	if err != nil || os.Getenv("DISTRIBUTED_CLAUDE_PROVIDER_USER") != account.Username || os.Getenv("HOME") != account.HomeDir {
		t.Fatal("DISTRIBUTED_CLAUDE_PROVIDER_USER and HOME must identify the authorized current macOS account")
	}
	p := &providerProof{home: account.HomeDir, user: account.Username, cli: os.Getenv("DISTRIBUTED_CLAUDE_PROVIDER_CLI"), work: t.TempDir()}
	if !filepath.IsAbs(p.cli) {
		t.Fatal("DISTRIBUTED_CLAUDE_PROVIDER_CLI must name the existing source-reviewed Claude executable")
	}
	// Retain the actual selected profile. Never clone a rotating refresh grant
	// into a temporary profile or redirect an existing credential-file authority.
	p.env = []string{"HOME=" + p.home, "USER=" + p.user, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8", "TERM=dumb"}
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR"} {
		if value, exists := os.LookupEnv(name); exists {
			// Caller validation: the host child runs in an owned empty working
			// directory. A relative profile would resolve to different storage
			// paths in the child while retaining the same raw service-name hash.
			if value != "" && !filepath.IsAbs(value) {
				t.Fatal("this proof requires absolute nonempty Claude profile directories; no native credential was read or changed")
			}
			p.env = append(p.env, name+"="+value)
		}
	}
	// Caller validation: never strip a custom authority to force the child to
	// production while the broker still observes the inherited custom setting.
	if os.Getenv("CLAUDE_CODE_CUSTOM_OAUTH_URL") != "" {
		t.Fatal("custom Claude OAuth URLs are unsupported by this production-provider proof; no native credential was read or changed")
	}
	p.env = append(p.env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	p.profile, err = claudecredentials.ResolveProfile(p.home, p.env, p.user)
	if err != nil {
		t.Fatal("could not resolve the existing selected Claude profile")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		if t.Failed() {
			t.Log("Failed phase:", p.phase)
			if p.credentialAction {
				t.Log("A credential-changing operation was submitted. Its provider/upstream write outcome may be UNKNOWN; failure does not establish rotation or rollback. Do not assume the freshest grant was persisted, or retry automatically.")
			} else {
				t.Log("No proof expiry update, model request or provider POST was submitted.")
			}
			t.Log("Existing native state was not restored or deleted by the proof driver.")
		}
	})
	checkProviderVersion(t, ctx, p)
	// Keep this proof native-only: an existing credential file introduces another
	// authority into same-process refresh recovery. Never read, move or delete a
	// file to bypass this precondition.
	p.requireNativeAuthority(t)
	search := providerSearchList(t, ctx, p)
	defer func() {
		if !bytes.Equal(search, providerSearchList(t, context.WithoutCancel(ctx), p)) {
			t.Error("Keychain search list changed")
		}
	}()
	p.mark(t, "native metadata before authorization")
	beforeAuth, err := readProviderMetadata(p.profile)
	if err != nil {
		t.Fatal(err)
	}
	// This is the sole prompt-enabled operation, after explicit consent and Aqua
	// checks. macOS may grant access; this code never rewrites the ACL itself.
	p.mark(t, "foreground native read authorization")
	if _, err := claudecredentials.NewKeychain("").ReadNative(p.profile); err != nil {
		t.Fatal("this proof executable could not obtain native read authorization")
	}
	p.mark(t, "recording post-authorization metadata baseline")
	p.metadata, err = readProviderMetadata(p.profile)
	if err != nil {
		t.Fatal(err)
	}
	if p.metadata.identity != beforeAuth.identity {
		t.Fatal("native item identity changed during authorization")
	}
	p.mark(t, "running read-only CLI auth status")
	checkProviderAuthMethod(t, ctx, p)
	p.mark(t, "CLI auth status returned; initial native metadata and read")
	initial := p.item(t)
	first := providerTokens(t, initial.Payload())
	defer func() {
		// Even on a partial failure, check metadata only. Never overwrite the
		// freshest native grant, delete the existing item or undo provider rotation.
		metadata, err := readProviderMetadata(p.profile)
		if err != nil {
			t.Error(err)
		} else {
			if metadata.identity != p.metadata.identity {
				t.Error("existing native item persistent identity changed after authorization; last phase:", p.phase)
			}
			p.logPartitionChange(t, metadata)
			if metadata.accessPolicy != p.metadata.accessPolicy {
				t.Error("existing native item access controls changed after authorization; last phase:", p.phase, "; changed ACL fields:", providerACLChangedFields(p.metadata.acl, metadata.acl))
			}
		}
	}()
	runProviderRotations(t, ctx, p, initial, first)
}

func (p *providerProof) item(t *testing.T) claudecredentials.Item {
	t.Helper()
	p.requireNativeAuthority(t)
	metadata, err := readProviderMetadata(p.profile)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.identity != p.metadata.identity {
		t.Fatal("existing native item persistent identity changed; phase:", p.phase)
	}
	p.logPartitionChange(t, metadata)
	if metadata.accessPolicy != p.metadata.accessPolicy {
		t.Fatal("existing native item access controls changed; phase:", p.phase, "; changed ACL fields:", providerACLChangedFields(p.metadata.acl, metadata.acl))
	}
	item, err := claudecredentials.NewKeychain("").ReadNative(p.profile)
	if err != nil {
		t.Fatal("existing native grant could not be read without prompting")
	}
	return item
}

func (p *providerProof) requireNativeAuthority(t *testing.T) {
	t.Helper()
	config := filepath.Join(p.home, ".claude")
	if selected := os.Getenv("CLAUDE_CONFIG_DIR"); selected != "" {
		config = selected
	}
	for _, directory := range []string{config, p.profile.Directory} {
		if _, err := os.Lstat(filepath.Join(directory, ".credentials.json")); !os.IsNotExist(err) {
			t.Fatal("selected profile has a credential file or cannot be inspected; native-only refresh proof is blocked and no credential file was read or changed")
		}
	}
}

func (p *providerProof) command(ctx context.Context, args ...string) *exec.Cmd {
	// The upstream 2.1.319 security writer may put a large payload in argv;
	// the operator accepted that upstream risk for this CI account. OUR driver
	// passes no credential in argv/env and retains no raw CLI output or stderr.
	// Cancellation owns only this process group, but can interrupt upstream
	// refresh or Keychain writes. A timeout/exit therefore leaves their outcome
	// UNKNOWN, not rolled back; freshest-grant guarantees apply only on success.
	args = append([]string{"--debug-file", os.DevNull}, args...)
	cmd := exec.CommandContext(ctx, p.cli, args...)
	cmd.Env, cmd.Dir, cmd.Stderr = p.env, p.work, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return errors.New("could not stop owned proof CLI process group")
		}
		return nil
	}
	return cmd
}

func checkProviderVersion(t *testing.T, ctx context.Context, p *providerProof) {
	t.Helper()
	file, err := os.Open(p.cli)
	if err != nil {
		t.Fatal("could not read existing Claude executable")
	}
	digest := sha256.New()
	_, readErr := io.Copy(digest, file)
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || hex.EncodeToString(digest.Sum(nil)) != providerCLISHA256 {
		t.Fatal("existing Claude does not match source-reviewed arm64 2.1.319; do not upgrade or substitute it for this proof")
	}
	output, err := p.command(ctx, "--version").Output()
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(output)), "2.1.319 ") {
		t.Fatal("installed Claude version check failed; raw output suppressed")
	}
	// One read-only help invocation before any artificial expiry. The matching
	// SHA above binds this executable to the inspected 2.1.319 root command's
	// public option declarations, including --restricted, --safe-mode,
	// --setting-sources, --tools, --strict-mcp-config, --no-session-persistence,
	// --disable-slash-commands and --max-budget-usd. Do not use --bare: its
	// documented behavior excludes OAuth/Keychain. --max-turns is hidden and
	// intentionally unused; only two user messages are supplied by this driver.
	if _, err := p.command(ctx, "--help").Output(); err != nil {
		t.Fatal("installed Claude help failed before any expiry change; raw output suppressed")
	}
}

func checkProviderAuthMethod(t *testing.T, ctx context.Context, p *providerProof) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	output, err := p.command(ctx, "auth", "status", "--json").Output()
	var status struct {
		LoggedIn bool   `json:"loggedIn"`
		Method   string `json:"authMethod"`
	}
	// An identity precondition only: API-key/model success must not stand in
	// for the real OAuth rotations that the rest of this proof requires.
	if err != nil || json.Unmarshal(output, &status) != nil || !status.LoggedIn || status.Method != "claude.ai" {
		t.Fatal("existing selected CLI authority is not a logged-in Claude OAuth account; no artificial expiry or provider refresh was attempted")
	}
}

func providerSearchList(t *testing.T, ctx context.Context, p *providerProof) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "list-keychains", "-d", "user")
	cmd.Env = p.env
	output, err := cmd.Output()
	if err != nil {
		t.Fatal("could not observe Keychain search list")
	}
	return output
}

func providerOAuth(t *testing.T, payload []byte) map[string]json.RawMessage {
	t.Helper()
	var document, grant map[string]json.RawMessage
	if json.Unmarshal(payload, &document) != nil || json.Unmarshal(document["claudeAiOauth"], &grant) != nil || grant == nil {
		t.Fatal("existing native credential has no usable OAuth object")
	}
	return grant
}

func providerTokens(t *testing.T, payload []byte) Grant {
	t.Helper()
	fields := providerOAuth(t, payload)
	var access, refresh string
	if json.Unmarshal(fields["accessToken"], &access) != nil || json.Unmarshal(fields["refreshToken"], &refresh) != nil || access == "" || refresh == "" {
		t.Fatal("existing native credential is missing real OAuth access/refresh tokens")
	}
	return Grant{Access: access, Refresh: refresh}
}

func expireProviderGrant(t *testing.T, p *providerProof, stage string) {
	t.Helper()
	p.mark(t, stage+": native expiry preflight and metadata")
	lock, err := acquireClaudeRefreshLock(p.profile.Directory)
	if err != nil {
		t.Fatal("could not acquire native locks to expire approved CI grant")
	}
	defer func() {
		if lock.close() != nil {
			t.Error("could not release owned native expiry locks")
		}
	}()
	item := p.item(t)
	if lock.check() != nil {
		t.Fatal("native expiry lock ownership was lost")
	}
	// The only artificial grant change: expiry, under Claude's real locks.
	// Native writes wait for definitive completion, including past ctx deadlines.
	p.mark(t, stage+": submitting native expiry update")
	p.credentialAction = true
	if claudecredentials.NewKeychain("").UpdateOAuth(item, map[string]json.RawMessage{"expiresAt": json.RawMessage("0")}) != nil {
		t.Fatal("could not expire the approved CI grant; native update failed")
	}
	p.mark(t, stage+": expiry update returned; checking native metadata")
	after := p.item(t)
	if providerTokens(t, item.Payload()) != providerTokens(t, after.Payload()) {
		t.Fatal("artificial expiry changed a token instead of only expiry")
	}
	checkProviderPreserved(t, item.Payload(), after.Payload(), false)
	checkProviderPreserved(t, item.Payload(), after.Payload(), true)
}

func checkProviderPreserved(t *testing.T, before, after []byte, grant bool) {
	t.Helper()
	var a, b map[string]json.RawMessage
	if grant {
		a, b = providerOAuth(t, before), providerOAuth(t, after)
	} else if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil {
		t.Fatal("could not compare unrelated native fields")
	}
	for key, value := range a {
		if !grant && key == "claudeAiOauth" || grant && (key == "accessToken" || key == "refreshToken" || key == "expiresAt") {
			continue
		}
		var compactA, compactB bytes.Buffer
		if json.Compact(&compactA, value) != nil || json.Compact(&compactB, b[key]) != nil || !bytes.Equal(compactA.Bytes(), compactB.Bytes()) {
			t.Fatal("native operation changed an unrelated credential field")
		}
	}
}

type providerHost struct {
	input    io.WriteCloser
	results  chan providerHostResult
	finished chan error
}

func startProviderHost(t *testing.T, ctx context.Context, p *providerProof) *providerHost {
	t.Helper()
	cmd := p.command(ctx, "--print", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence", "--safe-mode", "--restricted", "--tools", "", "--strict-mcp-config", "--setting-sources", "", "--disable-slash-commands", "--model", "haiku", "--max-budget-usd", "1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal("could not open host Claude input")
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal("could not open host Claude output")
	}
	if cmd.Start() != nil {
		t.Fatal("could not start installed host Claude")
	}
	host := &providerHost{input: input, results: make(chan providerHostResult, 4), finished: make(chan error, 1)}
	go func() {
		defer func() {
			close(host.results)
			host.finished <- cmd.Wait()
		}()
		scanProviderHostResults(ctx, output, host.results)
	}()
	return host
}

func (h *providerHost) turn(t *testing.T, ctx context.Context) {
	t.Helper()
	if _, err := io.WriteString(h.input, "{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"Reply with exactly OK.\"}}\n"); err != nil {
		t.Fatal("same host Claude process closed its input")
	}
	select {
	case result, open := <-h.results:
		if !open {
			t.Fatal("host CLI result stream closed before a result; raw CLI output suppressed")
		}
		if !result.success {
			t.Fatal("real model request failed: ", result.diagnostic(), "; raw CLI output suppressed")
		}
	case <-ctx.Done():
		t.Fatal("real model request exceeded proof deadline")
	}
}

// providerLeaseContext follows the actual broker-owned lock's irreversible
// compromise signal, not a proof-created approximation of a production lease.
// stop joins the watcher; refreshAtRealProvider defers it, so no watcher remains
// when its caller starts commit. Nothing reads the Unix socket concurrently.
func providerLeaseContext(parent context.Context, lease *claudeRefreshLock) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
		case <-lease.compromised:
			cancel()
		case <-lease.done:
			// Ordinary lease release also stops renewal, including broker
			// timeout/disconnect. Do not keep exchanging after that release.
			cancel()
		case <-stop:
		}
	}()
	return ctx, func() {
		close(stop)
		<-done
		cancel()
	}
}

func refreshAtRealProvider(t *testing.T, ctx context.Context, refresh string, fields map[string]json.RawMessage, lease *claudeRefreshLock) (string, string, uint64, string) {
	t.Helper()
	if raw, exists := fields["clientId"]; exists && string(raw) != "null" {
		var id string
		if json.Unmarshal(raw, &id) != nil || id != providerClientID {
			t.Fatal("existing grant does not use the native production client")
		}
	}
	var scopes []string
	if json.Unmarshal(fields["scopes"], &scopes) != nil || len(scopes) == 0 {
		t.Fatal("existing native OAuth grant has no scopes")
	}
	data, err := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": providerClientID, "scope": strings.Join(scopes, " ")})
	if err != nil {
		t.Fatal("could not encode provider refresh request")
	}
	exchangeCtx, stopWatching := providerLeaseContext(ctx, lease)
	defer stopWatching()
	request, err := http.NewRequestWithContext(exchangeCtx, http.MethodPost, providerTokenURL, bytes.NewReader(data))
	if err != nil {
		t.Fatal("could not construct production token request")
	}
	request.Header.Set("Content-Type", "application/json")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // Credential isolation: never forward a grant to an inherited proxy.
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// Check actual directory ownership immediately before lending the grant to
	// HTTP. Subsequent heartbeat-detected compromise cancels this request via
	// the real lease channel. Cancellation is best effort, NEVER provider rollback.
	if lease.check() != nil {
		t.Fatal("native broker lease was compromised before provider POST; no exchange attempted")
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal("production OAuth refresh outcome is unknown; no rollback or automatic retry; network details suppressed")
	}
	defer response.Body.Close() //nolint:errcheck // Response contents are never logged or persisted.
	if response.StatusCode != http.StatusOK {
		t.Fatal("production OAuth provider refused refresh; response suppressed; native grant was not restored")
	}
	var tokens struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires uint64 `json:"expires_in"`
		Scope   string `json:"scope"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&tokens) != nil || tokens.Access == "" || tokens.Refresh == "" || tokens.Expires == 0 || tokens.Expires > uint64((365*24*time.Hour)/time.Second) {
		t.Fatal("provider refresh response is unusable; rotation outcome is unknown; no rollback or retry")
	}
	return tokens.Access, tokens.Refresh, uint64(time.Now().UnixMilli()) + tokens.Expires*1000, tokens.Scope
}

func runProviderRotations(t *testing.T, ctx context.Context, p *providerProof, initial claudecredentials.Item, first Grant) {
	t.Helper()
	p.mark(t, "constructing production broker and loading initial native grant")
	catalog, err := sandbox.DefaultCatalog()
	if err != nil || catalog.Services["anthropic"].OAuth.TokenEndpoint != providerTokenURL {
		t.Fatal("shipped catalog must select source-reviewed production OAuth endpoint")
	}
	store, err := NewStore(catalog, p.home, claudecredentials.Keychain{})
	if err != nil || store.sources["anthropic"].native == nil || store.sources["anthropic"].native.profile != p.profile {
		t.Fatal("production broker must select the same existing native profile")
	}
	loaded, err := store.Load(ctx, "anthropic")
	if err != nil || loaded.Access != first.Access || loaded.Refresh != first.Refresh {
		t.Fatal("production broker did not initially load the existing native grant")
	}
	sentinels, err := NewSentinelStore(p.work)
	if err != nil {
		t.Fatal("could not create owned sentinel state")
	}
	minted, err := NewMintStore(p.work)
	if err != nil {
		t.Fatal("could not create owned mint state")
	}
	// macOS Unix socket path limit includes its terminating byte. The temporary
	// directory can be long on macOS, so use a separate owned short directory.
	socketDir, err := os.MkdirTemp("/tmp", "distributed-refresh-proof-")
	if err != nil {
		t.Fatal("could not create owned socket directory")
	}
	defer func() {
		if os.RemoveAll(socketDir) != nil {
			t.Error("could not remove owned socket directory")
		}
	}()
	socket := filepath.Join(socketDir, "b.sock")
	broker, err := Listen(ctx, socket, store, sentinels, minted)
	if err != nil {
		t.Fatal("could not start real native OAuth broker")
	}
	observedLease := make(chan *claudeRefreshLock, 1)
	nativeSource := store.sources["anthropic"]
	acquireNotice := "grant-unavailable:anthropic/" + p.profile.Service + "/" + p.profile.Account
	broker.Notify = func(key, service string, err error) {
		if err != nil || key != acquireNotice || service != "anthropic" {
			return
		}
		// Existing healthy-acquire notification runs under handleLease's
		// source.mu. Healthy handle(load) notifications hold it too but have
		// no native lease. The asynchronous compromise watcher only reports
		// errors, rejected above. Read the lease pointer ONLY in this callback;
		// publish it through the channel before the handler sends its response.
		if lease := nativeSource.native.lease; lease != nil {
			observedLease <- lease
		}
	}
	brokerCtx, stopBroker := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- broker.Serve(brokerCtx) }()
	defer func() {
		stopBroker()
		closeErr := broker.Close()
		if serveErr := <-served; closeErr != nil || serveErr != nil {
			t.Error("owned broker shutdown failed")
		}
	}()
	expireProviderGrant(t, p, "first host")
	hostCtx, stopHost := context.WithCancel(ctx)
	p.mark(t, "starting installed host CLI")
	host := startProviderHost(t, hostCtx, p)
	stopped := false
	defer func() {
		if err := host.input.Close(); err != nil && !stopped {
			t.Error("could not close owned host input")
		}
		stopHost()
		if !stopped {
			select {
			case <-host.finished:
			case <-time.After(providerShutdownTimeout):
				t.Error("owned host process-group shutdown and upstream refresh/write completion remain UNKNOWN")
			}
		}
	}()
	p.mark(t, "sending first model request")
	host.turn(t, ctx)
	p.mark(t, "first model result received; checking post-host native metadata")
	afterHost := p.item(t)
	second := providerTokens(t, afterHost.Payload())
	if second.Access == first.Access || second.Refresh == first.Refresh {
		t.Fatal("first host turn did not rotate both tokens; model success is not refresh proof")
	}
	checkProviderPreserved(t, initial.Payload(), afterHost.Payload(), false)
	loaded, err = store.Load(ctx, "anthropic")
	if err != nil || loaded.Access != second.Access || loaded.Refresh != second.Refresh {
		t.Fatal("broker did not observe actual host rotation")
	}
	t.Log("First host token rotation and broker reload verified")
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		t.Fatal("could not connect proof driver to real broker socket")
	}
	defer conn.Close() //nolint:errcheck // Owned connection; broker shutdown also releases it.
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		t.Fatal("could not bound real broker connection")
	}
	encoder, decoder := json.NewEncoder(conn), json.NewDecoder(conn)
	id := sandbox.GrantID("tpc_providerproof", "anthropic")
	if encoder.Encode(Request{Action: actionAcquire, GrantID: id}) != nil {
		t.Fatal("broker acquire request failed")
	}
	var lease Response
	if decoder.Decode(&lease) != nil || lease.Error != "" || lease.Access != second.Access || lease.Refresh != second.Refresh {
		t.Fatal("broker native lease did not reload the host grant")
	}
	var nativeLease *claudeRefreshLock
	select {
	case nativeLease = <-observedLease:
	case <-ctx.Done():
		t.Fatal("actual native broker lease was not observed; no provider exchange attempted")
	}
	// Verify both native directory locks really exclude another acquirer while
	// the Unix-socket lease owns the provider exchange.
	for _, path := range []string{filepath.Join(p.profile.Directory, ".oauth_refresh.lock"), providerRealDirectory(t, p.profile.Directory) + ".lock"} {
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Fatal("broker lease does not hold both native refresh locks")
		}
	}
	if other, err := acquireClaudeRefreshLock(p.profile.Directory); err == nil {
		if other.close() != nil {
			t.Error("could not release unexpected second native lease")
		}
		t.Fatal("broker lease did not exclude a second native refresh holder")
	} else if !errors.Is(err, errClaudeRefreshBusy) {
		t.Fatal("native contention check failed for a reason other than held locks")
	}
	p.mark(t, "broker acquired native lease; pre-POST native metadata")
	beforeBroker := p.item(t)
	p.mark(t, "submitting real provider refresh POST under native broker lease")
	access, refresh, expiry, scope := refreshAtRealProvider(t, ctx, lease.Refresh, providerOAuth(t, beforeBroker.Payload()), nativeLease)
	// The HTTP watcher has been joined before this check and commit. Do not
	// bypass a compromised lease even if the provider already accepted refresh.
	if nativeLease.check() != nil {
		t.Fatal("provider exchange completed after native lease compromise; persistence is UNKNOWN; no rollback or automatic retry")
	}
	p.mark(t, "provider response received; submitting broker commit")
	// Commit FIRST, even if provider unexpectedly reused a token. Once refresh
	// succeeds the returned grant is freshest; assertions must not discard it.
	if encoder.Encode(Request{Action: actionCommit, GrantID: id, Generation: lease.Generation, Access: access, Refresh: refresh, ExpiresAt: &expiry, Scope: scope}) != nil {
		t.Fatal("provider rotated but broker commit delivery is unknown; existing item retained; no rollback or automatic retry")
	}
	var committed Response
	if decoder.Decode(&committed) != nil || committed.OK == nil || !*committed.OK || committed.Error != "" {
		t.Fatal("provider rotated but native broker commit is unverified; existing item retained; no rollback or automatic retry")
	}
	p.mark(t, "broker commit returned; checking native metadata")
	afterBroker := p.item(t)
	third := providerTokens(t, afterBroker.Payload())
	if third.Access != access || third.Refresh != refresh {
		t.Fatal("native store does not contain committed real provider grant")
	}
	if access == lease.Access || refresh == lease.Refresh {
		t.Fatal("provider did not rotate both broker tokens; shared refresh remains unproven")
	}
	checkProviderPreserved(t, beforeBroker.Payload(), afterBroker.Payload(), false)
	checkProviderPreserved(t, beforeBroker.Payload(), afterBroker.Payload(), true)
	checkProviderGuest(t, ctx, p, catalog, store, sentinels, socket, []Grant{first, second, third})
	t.Log("Real provider rotation through native broker acquire/commit verified")
	// Keep the SAME actual CLI alive. A successful request with its cached valid
	// access token is insufficient: the native item must rotate again.
	expireProviderGrant(t, p, "same-host recovery")
	p.mark(t, "sending second model request to same host process")
	host.turn(t, ctx)
	p.mark(t, "second model result received; checking recovery native metadata")
	afterRecovery := p.item(t)
	fourth := providerTokens(t, afterRecovery.Payload())
	if fourth.Access == third.Access || fourth.Refresh == third.Refresh || fourth.Access == second.Access || fourth.Refresh == second.Refresh {
		t.Fatal("same host process did not refresh after broker rotation; cached model success is not recovery proof")
	}
	checkProviderPreserved(t, initial.Payload(), afterRecovery.Payload(), false)
	loaded, err = store.Load(ctx, "anthropic")
	if err != nil || loaded.Access != fourth.Access || loaded.Refresh != fourth.Refresh {
		t.Fatal("broker did not observe same-host recovery rotation")
	}
	checkProviderGuest(t, ctx, p, catalog, store, sentinels, socket, []Grant{first, second, third, fourth})
	if host.input.Close() != nil {
		t.Fatal("could not close host input after proof")
	}
	select {
	case err := <-host.finished:
		stopped = true
		if err != nil {
			t.Fatal("owned Claude process did not exit successfully; output suppressed")
		}
	case <-ctx.Done():
		t.Fatal("owned Claude process did not exit before deadline")
	}
	t.Log("Same-process host recovery, broker reload, native identity, ordinary ACL controls and sentinel-only guest composition verified; partition memberships are OS-managed; freshest grant remains current")
}

func providerRealDirectory(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal("could not resolve native lock directory")
	}
	return real
}

func checkProviderGuest(t *testing.T, ctx context.Context, p *providerProof, catalog *sandbox.Catalog, store *Store, sentinels *SentinelStore, socket string, tokens []Grant) {
	t.Helper()
	guest, err := Compose(ctx, "tpc_providerproof", "anthropic", *catalog.Services["anthropic"].OAuth, store, sentinels, socket)
	if err != nil {
		t.Fatal("real sentinel-only guest composition failed")
	}
	if guest.AccessSentinel == "" || guest.RefreshSentinel == "" {
		t.Fatal("real guest composition did not contain both sentinels")
	}
	encoded, err := json.Marshal(guest)
	if err != nil {
		t.Fatal("could not inspect guest composition in memory")
	}
	for _, grant := range tokens {
		if bytes.Contains(encoded, []byte(grant.Access)) || bytes.Contains(encoded, []byte(grant.Refresh)) {
			t.Fatal("guest composition contains a real observed token")
		}
	}
}
