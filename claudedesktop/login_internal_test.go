package claudedesktop

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The operator's own SSH configuration: comments, a global option and Host
// blocks, no trailing newline.
const operatorSSHConfig = "# my config\nAddKeysToAgent yes\n\nHost work\n  HostName work.example.com\n  User me\n\nHost *\n  ServerAliveInterval 60"

func noWarnings(t *testing.T) func(string) {
	t.Helper()
	return func(message string) { t.Errorf("unexpected warning: %s", message) }
}

func TestLoginAddsTheIncludeOnceAtTheTopAndLogoutRestoresTheConfig(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if err := os.Mkdir(paths.UserSSHDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.UserSSHConfig(), []byte(operatorSSHConfig), 0o644); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		creds, err := Login(t.Context(), paths, hub.url+"/", knownPassword(testPassword), time.Now(), noWarnings(t))
		if err != nil {
			t.Fatal(err)
		}
		if creds.Hub != hub.url || creds.Token == "" || time.Until(creds.Expires) < 29*24*time.Hour {
			t.Fatalf("credentials %+v", creds)
		}
	}
	got := readFile(t, paths.UserSSHConfig())
	block, err := includeBlock(paths)
	if err != nil {
		t.Fatal(err)
	}
	if want := block + "\n" + operatorSSHConfig; got != want {
		t.Fatalf("~/.ssh/config after two logins:\n%s\nwant:\n%s", got, want)
	}
	if !strings.HasPrefix(got, includeBegin+"\nInclude \""+paths.SSHConfig()+"\"\n") {
		t.Fatalf("Include block is not at the top:\n%s", got)
	}
	if info, err := os.Stat(paths.UserSSHConfig()); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("~/.ssh/config mode %v, %v; want the operator's 0644", info.Mode().Perm(), err)
	}
	for path, mode := range map[string]fs.FileMode{
		paths.State: 0o700, paths.Credentials(): 0o600, paths.Key(): 0o600, paths.Key() + ".pub": 0o600,
	} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v; want mode %v", path, err, mode)
		}
	}
	creds, err := LoadCredentials(paths)
	if err != nil {
		t.Fatal(err)
	}
	if hub.requests("/api/auth/logout") != 1 {
		t.Fatalf("the second login closed %d sessions, want the first one", hub.requests("/api/auth/logout"))
	}

	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, paths.UserSSHConfig()); got != operatorSSHConfig {
		t.Fatalf("~/.ssh/config after logout:\n%q\nwant:\n%q", got, operatorSSHConfig)
	}
	if _, err := os.Stat(paths.State); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("state directory after logout: %v", err)
	}
	// The hub session is closed.
	if err := newHubClient(creds.Hub, creds.Token).do(t.Context(), http.MethodGet, "/api/overview", nil, nil, nil); !IsUnauthorized(err) {
		t.Fatalf("the session still works after logout: %v", err)
	}
}

// An editor that converts ~/.ssh/config to CRLF after login leaves the block
// recognisable: a second login updates it in place with CRLF lines, and
// logout restores the operator's CRLF file exactly.
func TestIncludeBlockSurvivesAConversionToCRLF(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if err := os.Mkdir(paths.UserSSHDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.UserSSHConfig(), []byte(operatorSSHConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	crlf := func(text string) string { return strings.ReplaceAll(text, "\n", "\r\n") }
	if err := os.WriteFile(paths.UserSSHConfig(), []byte(crlf(readFile(t, paths.UserSSHConfig()))), 0o600); err != nil {
		t.Fatal(err)
	}
	if present, err := IncludePresent(paths); err != nil || !present {
		t.Fatalf("Include present after the conversion: %v, %v", present, err)
	}
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	block, err := includeBlock(paths)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, paths.UserSSHConfig()), crlf(block+"\n"+operatorSSHConfig); got != want {
		t.Fatalf("~/.ssh/config after the second login:\n%q\nwant:\n%q", got, want)
	}
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, paths.UserSSHConfig()), crlf(operatorSSHConfig); got != want {
		t.Fatalf("~/.ssh/config after logout:\n%q\nwant:\n%q", got, want)
	}
}

// login writes the block with the line ending of an existing CRLF file.
func TestIncludeBlockUsesTheFilesLineEnding(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if err := os.Mkdir(paths.UserSSHDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	operator := strings.ReplaceAll(operatorSSHConfig, "\n", "\r\n")
	if err := os.WriteFile(paths.UserSSHConfig(), []byte(operator), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	block, err := includeBlock(paths)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, paths.UserSSHConfig()), strings.ReplaceAll(block+"\n", "\n", "\r\n")+operator; got != want {
		t.Fatalf("~/.ssh/config after login:\n%q\nwant:\n%q", got, want)
	}
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, paths.UserSSHConfig()); got != operator {
		t.Fatalf("~/.ssh/config after logout:\n%q\nwant:\n%q", got, operator)
	}
}

func TestLoginWithoutSSHConfigAndLogoutRemovesWhatItCreated(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]fs.FileMode{paths.UserSSHDir(): 0o700, paths.UserSSHConfig(): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v; want mode %v", path, err, mode)
		}
	}
	present, err := IncludePresent(paths)
	if err != nil || !present {
		t.Fatalf("Include present: %v, %v", present, err)
	}
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.UserSSHDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("~/.ssh after logout: %v, want it removed", err)
	}
}

func TestLogoutKeepsAnSSHConfigThatGainedContent(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	// The operator adds a host after login, and a key beside the config.
	file, err := os.OpenFile(paths.UserSSHConfig(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("Host added\n  User me\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, paths.UserSSHConfig()); got != "Host added\n  User me\n" {
		t.Fatalf("~/.ssh/config after logout: %q", got)
	}
}

func TestLoginRefusesAWrongPasswordAndAnotherHub(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if _, err := Login(t.Context(), paths, hub.url, knownPassword("wrong"), time.Now(), noWarnings(t)); err == nil || !strings.Contains(err.Error(), "refused the password") {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := os.Stat(paths.Credentials()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a refused login stored credentials: %v", err)
	}
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := Login(t.Context(), paths, "https://other.example", knownPassword(testPassword), time.Now(), noWarnings(t)); err == nil || !strings.Contains(err.Error(), "logout first") {
		t.Fatalf("login to a second hub: %v", err)
	}
}

// knownPassword answers Login's password question with password.
func knownPassword(password string) func() (string, error) {
	return func() (string, error) { return password, nil }
}

// Every check that can refuse a login runs before the password is asked:
// the operator types it only for a login that can go ahead.
func TestLoginRefusesBeforeAskingThePassword(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	notAsked := func() (string, error) {
		t.Error("the password was asked for a login that is refused")
		return "", errors.New("the password was asked")
	}
	for hubURL, want := range map[string]string{
		"ftp://hub.example.com": "must be an http or https URL",
		"https://other.example": "logout first",
		"http://hub.lan":        "must use https unless the hub is on this machine",
	} {
		if _, err := Login(t.Context(), paths, hubURL, notAsked, time.Now(), noWarnings(t)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("login to %s: %v, want %q", hubURL, err, want)
		}
	}
	// A logout that stopped after moving the login aside.
	if err := os.Rename(paths.Credentials(), paths.LoggingOut()); err != nil {
		t.Fatal(err)
	}
	if _, err := Login(t.Context(), paths, hub.url, notAsked, time.Now(), noWarnings(t)); err == nil || !strings.Contains(err.Error(), "a logout did not finish") {
		t.Fatalf("login during an unfinished logout: %v", err)
	}
}

func TestLoginFollowsASymlinkedSSHConfig(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	dotfiles := filepath.Join(paths.Home, "dotfiles")
	if err := os.MkdirAll(dotfiles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dotfiles, "ssh_config"), []byte(operatorSSHConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(paths.UserSSHDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dotfiles, "ssh_config"), paths.UserSSHConfig()); err != nil {
		t.Fatal(err)
	}
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(paths.UserSSHConfig()); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("~/.ssh/config is no longer a link: %v", err)
	}
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dotfiles, "ssh_config")); got != operatorSSHConfig {
		t.Fatalf("linked config after logout: %q", got)
	}
}

func TestSyncOnARefusedLoginKeepsRunningAndStopsPolling(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	hub.topic("tpc_one", "One")
	paths := testPaths(t)
	creds := loggedIn(t, paths, hub.url)
	creds.Token = "a-closed-session"
	if err := writeJSON(paths.Credentials(), creds); err != nil {
		t.Fatal(err)
	}
	log := &logBuffer{}
	syncer := newSyncer(t, paths)
	syncer.Logger = slog.New(slog.NewTextHandler(log, nil))
	ctx, cancel := context.WithCancel(t.Context())
	tick := make(chan time.Time)
	done := make(chan error, 1)
	go func() { done <- syncer.run(ctx, tick) }()

	// Each send returns once the loop takes it, after the previous sync.
	for range 5 {
		tick <- time.Now()
	}
	if got := hub.requests("/api/overview"); got != 1 {
		t.Fatalf("the hub was asked %d times after a 401, want once", got)
	}
	if strings.Count(log.String(), "The hub refused the login") != 1 {
		t.Fatalf("want one log line about the refused login:\n%s", log.String())
	}

	// A new login resumes the sync.
	creds.Token = hubSession(t, hub)
	if err := writeJSON(paths.Credentials(), creds); err != nil {
		t.Fatal(err)
	}
	tick <- time.Now()
	tick <- time.Now()
	if got := hub.requests("/api/overview"); got < 2 {
		t.Fatalf("the hub was not asked again after a new login: %d", got)
	}
	if !strings.Contains(readFile(t, paths.SSHConfig()), "Host "+Alias(HubID(hub.url), "tpc_one")) {
		t.Fatal("ssh_config lacks the topic after the new login")
	}
	select {
	case err := <-done:
		t.Fatalf("sync returned before it was stopped: %v", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("sync ended with %v", err)
	}
}

func TestSSHConfigRendersEveryTopic(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/op", State: "/home/op/.config/distributed/claude-desktop"}
	got, err := renderSSHConfig(paths, "/opt/homebrew/bin/distributed-claude-desktop", "abcd0123",
		[]Topic{{ID: "tpc_one", Name: "One"}, {ID: "tpc_two", Name: "Two"}}, map[string]string{"tpc_two": "dev"})
	if err != nil {
		t.Fatal(err)
	}
	want := `# Written by distributed-claude-desktop sync; changes are overwritten.

Host dsbx-abcd0123-tpc_one
  HostName tpc_one
  User agent
  ProxyCommand '/opt/homebrew/bin/distributed-claude-desktop' connect --user %r tpc_one
  IdentityFile "/home/op/.config/distributed/claude-desktop/id_ed25519"
  IdentitiesOnly yes
  UserKnownHostsFile "/home/op/.config/distributed/claude-desktop/known_hosts"
  StrictHostKeyChecking yes
  HostKeyAlias dsbx-abcd0123-tpc_one
  ForwardAgent no
  ServerAliveInterval 30

Host dsbx-abcd0123-tpc_two
  HostName tpc_two
  User dev
  ProxyCommand '/opt/homebrew/bin/distributed-claude-desktop' connect --user %r tpc_two
  IdentityFile "/home/op/.config/distributed/claude-desktop/id_ed25519"
  IdentitiesOnly yes
  UserKnownHostsFile "/home/op/.config/distributed/claude-desktop/known_hosts"
  StrictHostKeyChecking yes
  HostKeyAlias dsbx-abcd0123-tpc_two
  ForwardAgent no
  ServerAliveInterval 30
`
	if got != want {
		t.Fatalf("ssh_config:\n%s\nwant:\n%s", got, want)
	}
	if _, err := renderSSHConfig(paths, "/bin/it's", "abcd0123", nil, nil); err == nil {
		t.Fatal("a quote in the executable path was accepted")
	}
}

func TestKnownHostsReplacesOnlyTheTopicsLines(t *testing.T) {
	t.Parallel()
	content := "dsbx-a-tpc_one ssh-ed25519 OLD\ndsbx-a-tpc_two ssh-ed25519 KEEP\n"
	got := replaceKnownHosts(content, "dsbx-a-tpc_one", knownHostsLines("dsbx-a-tpc_one", []string{"ssh-ed25519 NEW"}))
	if want := "dsbx-a-tpc_two ssh-ed25519 KEEP\ndsbx-a-tpc_one ssh-ed25519 NEW\n"; got != want {
		t.Fatalf("known_hosts = %q, want %q", got, want)
	}
}

// A sync tick that read the login and asked the hub before a logout writes
// nothing after it: the logout's result stands and the service keeps
// running, idle, until the next login.
func TestSyncTickRacingALogoutWritesNothingAfterIt(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	hub.topic("tpc_one", "One")
	paths := testPaths(t)
	if err := os.Mkdir(paths.UserSSHDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.UserSSHConfig(), []byte(operatorSSHConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSettingsFile(t, paths, foreignSettings)
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	syncer := newSyncer(t, paths)
	syncer.Once(t.Context())
	if !strings.Contains(readFile(t, paths.Settings()), EntryID(HubID(hub.url), "tpc_one")) {
		t.Fatal("precondition: the first sync did not list the topic")
	}

	// The next tick has the hub's answer, still under the login, when the
	// logout runs; it receives the answer after the logout.
	arrived, release := hub.holdOverview()
	defer release()
	ticked := make(chan struct{})
	go func() {
		defer close(ticked)
		syncer.Once(t.Context())
	}()
	<-arrived
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	release()
	<-ticked
	syncer.Once(t.Context())

	if got := readFile(t, paths.Settings()); got != foreignSettings {
		t.Fatalf("settings after a sync raced the logout:\n%s\nwant:\n%s", got, foreignSettings)
	}
	if got := readFile(t, paths.UserSSHConfig()); got != operatorSSHConfig {
		t.Fatalf("~/.ssh/config after a sync raced the logout:\n%q", got)
	}
	if _, err := os.Stat(paths.State); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the state directory exists after a sync raced the logout: %v", err)
	}
	if got := hub.requests("/api/overview"); got != 2 {
		t.Fatalf("the hub was asked %d times, want twice: a sync without a login does not ask", got)
	}
}

func TestLogoutStoppedPartWayRunsAgainAndBlocksALogin(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	hub.topic("tpc_one", "One")
	paths := testPaths(t)
	writeSettingsFile(t, paths, foreignSettings)
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	newSyncer(t, paths).Once(t.Context())
	// A logout that stopped after moving the login aside.
	if err := os.Rename(paths.Credentials(), paths.LoggingOut()); err != nil {
		t.Fatal(err)
	}
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err == nil || !strings.Contains(err.Error(), "a logout did not finish") {
		t.Fatalf("login during an unfinished logout: %v", err)
	}
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, paths.Settings()); got != foreignSettings {
		t.Fatalf("settings after the repeated logout:\n%s", got)
	}
	if _, err := os.Stat(paths.State); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the state directory exists after the repeated logout: %v", err)
	}
}

// resolveLink answers a missing file as named and reports any other failure
// to read the path.
func TestResolveLinkReportsAnUnreadablePath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "config")
	if got, err := resolveLink(missing); err != nil || got != missing {
		t.Fatalf("missing file: %q, %v; want it as named", got, err)
	}
	notADir := filepath.Join(dir, "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveLink(filepath.Join(notADir, "config")); err == nil {
		t.Fatalf("a path below a file resolved to %q", got)
	}
}

// A private key whose public half was removed gets it back from the private
// key: login keeps the helper's key rather than failing.
func TestLoginRestoresAMissingPublicKey(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	paths := testPaths(t)
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, paths.Key()+".pub")
	private := readFile(t, paths.Key())
	if err := os.Remove(paths.Key() + ".pub"); err != nil {
		t.Fatal(err)
	}
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatalf("login without the public key: %v", err)
	}
	if got := readFile(t, paths.Key()+".pub"); got != before {
		t.Fatalf("public key = %q, want the private key's %q", got, before)
	}
	if readFile(t, paths.Key()) != private {
		t.Fatal("login replaced the private key")
	}
	if info, err := os.Stat(paths.Key() + ".pub"); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("public key: %v; want mode 0600", err)
	}
}
