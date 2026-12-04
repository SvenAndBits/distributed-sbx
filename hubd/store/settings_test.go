package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestPreviewCapPersistence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := freshDatabase(t)
	hub := openAt(t, path)
	if got, err := hub.PreviewCap(ctx); err != nil || got != DefaultPreviewCap {
		t.Fatalf("default preview cap = %d, %v", got, err)
	}
	for _, want := range []int64{MinPreviewCap, 64 << 20, MaxPreviewCap} {
		if err := hub.SetPreviewCap(ctx, want); err != nil {
			t.Fatal(err)
		}
		if err := hub.Close(); err != nil {
			t.Fatal(err)
		}
		hub = openAt(t, path)
		if got, err := hub.PreviewCap(ctx); err != nil || got != want {
			t.Fatalf("reopened preview cap = %d, %v; want %d", got, err, want)
		}
	}
	for _, invalid := range []int64{-1, 0, MinPreviewCap - 1, MaxPreviewCap + 1} {
		if err := hub.SetPreviewCap(ctx, invalid); !errors.Is(err, ErrInvalidPreviewCap) {
			t.Fatalf("set invalid cap %d: %v", invalid, err)
		}
		if got, err := hub.PreviewCap(ctx); err != nil || got != MaxPreviewCap {
			t.Fatalf("invalid update changed cap: %d, %v", got, err)
		}
	}
	for _, invalid := range []string{"NULL", "0", "536870913", "1048576.5"} {
		if _, err := hub.writer.ExecContext(ctx, "UPDATE preview_settings SET cap = "+invalid); err == nil {
			t.Fatalf("database accepted invalid cap %v", invalid)
		}
	}
	for range 2 {
		if err := hub.ClearPreviewCap(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	hub = openAt(t, path)
	if got, err := hub.PreviewCap(ctx); err != nil || got != DefaultPreviewCap {
		t.Fatalf("cleared preview cap = %d, %v", got, err)
	}
}

func TestRelayRewriteHostPersistence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := freshDatabase(t)
	hub := openAt(t, path)
	if got, err := hub.RelayRewriteHost(ctx); err != nil || got {
		t.Fatalf("fresh default = %v, %v", got, err)
	}
	for _, want := range []bool{true, false} {
		if err := hub.SetRelayRewriteHost(ctx, want); err != nil {
			t.Fatal(err)
		}
		if err := hub.Close(); err != nil {
			t.Fatal(err)
		}
		hub = openAt(t, path)
		if got, err := hub.RelayRewriteHost(ctx); err != nil || got != want {
			t.Fatalf("reopened default = %v, %v; want %v", got, err, want)
		}
	}
	if _, err := hub.writer.ExecContext(ctx, "UPDATE relay_settings SET rewrite_host = NULL"); err == nil {
		t.Fatal("persisted null rewrite default")
	}
	if _, err := hub.writer.ExecContext(ctx, "UPDATE relay_settings SET rewrite_host = 2"); err == nil {
		t.Fatal("persisted non-boolean rewrite default")
	}
}

func TestSandboxLogLevelDefaultsOffAndRoundTrips(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)

	level, err := hub.SandboxLogLevel(ctx)
	if err != nil {
		t.Fatalf("read default sandbox log level: %v", err)
	}
	if level != protocol.SandboxLogOff {
		t.Fatalf("default sandbox log level = %q, want off", level)
	}

	if err := hub.SetSandboxLogLevel(ctx, protocol.SandboxLogTrace); err != nil {
		t.Fatalf("set sandbox log level: %v", err)
	}
	if level, err = hub.SandboxLogLevel(ctx); err != nil || level != protocol.SandboxLogTrace {
		t.Fatalf("sandbox log level after set = %q, %v; want trace, nil", level, err)
	}

	if err := hub.ClearSandboxLogLevel(ctx); err != nil {
		t.Fatalf("clear sandbox log level: %v", err)
	}
	if level, err = hub.SandboxLogLevel(ctx); err != nil || level != protocol.SandboxLogOff {
		t.Fatalf("sandbox log level after clear = %q, %v; want off, nil", level, err)
	}
}

func TestSandboxInstrumentationDefaultsOffAndRoundTrips(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)

	on, err := hub.SandboxInstrumentation(ctx)
	if err != nil || on {
		t.Fatalf("default sandbox instrumentation = %v, %v; want off, nil", on, err)
	}
	// Turning it on twice keeps the single row; off removes it.
	for _, want := range []bool{true, true, false, false} {
		if err := hub.SetSandboxInstrumentation(ctx, want); err != nil {
			t.Fatalf("set sandbox instrumentation %v: %v", want, err)
		}
		if on, err = hub.SandboxInstrumentation(ctx); err != nil || on != want {
			t.Fatalf("sandbox instrumentation = %v, %v; want %v, nil", on, err, want)
		}
	}
}

// customFirst is a valid list with the custom entry first and on: paths and
// arguments as given, then the default order of the rest.
func customFirst(path string, args ...string) protocol.ShellList {
	list := protocol.ShellList{Entries: []protocol.ShellEntry{
		{Kind: protocol.ShellCustom, Enabled: true, Paths: []string{path}, Args: append([]string{}, args...)},
	}}
	for _, entry := range protocol.DefaultShellList().Entries {
		if entry.Kind != protocol.ShellCustom {
			list.Entries = append(list.Entries, entry)
		}
	}
	return list
}

// A fresh hub answers the default list without a row; a saved list comes back
// as saved, including a disabled entry keeping its place; saving again
// replaces the whole list.
func TestTheShellListDefaultsAndRoundTrips(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)
	list, err := hub.ShellList(ctx)
	if err != nil || !reflect.DeepEqual(list, protocol.DefaultShellList()) {
		t.Fatalf("fresh list = %+v, %v; want the default", list, err)
	}

	reordered := protocol.ShellList{Entries: []protocol.ShellEntry{
		{Kind: protocol.ShellBash, Enabled: true},
		{Kind: protocol.ShellCustom, Enabled: true, Paths: []string{"/opt/homebrew/bin/nu", "/usr/bin/nu"}, Args: []string{"--login"}},
		{Kind: protocol.ShellFish, Enabled: false},
		{Kind: protocol.ShellZsh, Enabled: false},
		{Kind: protocol.ShellNu, Enabled: false},
		{Kind: protocol.ShellSh, Enabled: true},
	}}
	if err := hub.SetShellList(ctx, reordered); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, err := hub.ShellList(ctx)
	if err != nil || !reflect.DeepEqual(got, reordered) {
		t.Fatalf("stored list = %+v, %v; want %+v", got, err, reordered)
	}

	if err := hub.SetShellList(ctx, protocol.DefaultShellList()); err != nil {
		t.Fatalf("set default: %v", err)
	}
	got, err = hub.ShellList(ctx)
	if err != nil || !reflect.DeepEqual(got, protocol.DefaultShellList()) {
		t.Fatalf("replaced list = %+v, %v", got, err)
	}
}

// The list is refused whole when it is not complete, when sh is not the
// enabled last entry, when a predefined kind carries paths, or when a custom
// path is not absolute.
func TestTheShellListIsValidatedAsOneValue(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)
	base := protocol.DefaultShellList()
	edit := func(change func(list *protocol.ShellList)) protocol.ShellList {
		list := protocol.ShellList{Entries: slices.Clone(base.Entries)}
		change(&list)
		return list
	}
	for name, list := range map[string]protocol.ShellList{
		"missing a kind":  edit(func(l *protocol.ShellList) { l.Entries = l.Entries[1:] }),
		"a repeated kind": edit(func(l *protocol.ShellList) { l.Entries[0] = l.Entries[1] }),
		"an unknown kind": edit(func(l *protocol.ShellList) { l.Entries[0].Kind = "ksh" }),
		"sh switched off": edit(func(l *protocol.ShellList) { l.Entries[len(l.Entries)-1].Enabled = false }),
		"sh not last": edit(func(l *protocol.ShellList) {
			l.Entries[0], l.Entries[len(l.Entries)-1] = l.Entries[len(l.Entries)-1], l.Entries[0]
		}),
		"paths on bash": edit(func(l *protocol.ShellList) {
			for i := range l.Entries {
				if l.Entries[i].Kind == protocol.ShellBash {
					l.Entries[i].Paths = []string{"/bin/bash"}
				}
			}
		}),
		"a relative custom path": edit(func(l *protocol.ShellList) {
			for i := range l.Entries {
				if l.Entries[i].Kind == protocol.ShellCustom {
					l.Entries[i].Paths = []string{"nu"}
				}
			}
		}),
		"too many custom arguments": edit(func(l *protocol.ShellList) {
			for i := range l.Entries {
				if l.Entries[i].Kind == protocol.ShellCustom {
					l.Entries[i].Args = make([]string, maxShellArgs+1)
				}
			}
		}),
	} {
		if err := hub.SetShellList(ctx, list); !errors.Is(err, ErrInvalidLaunchSettings) {
			t.Errorf("%s: error = %v, want ErrInvalidLaunchSettings", name, err)
		}
	}
	got, err := hub.ShellList(ctx)
	if err != nil || !reflect.DeepEqual(got, base) {
		t.Fatalf("a refused save changed the list: %+v, %v", got, err)
	}
}

func TestLaunchShellsStoreJSONArguments(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)
	if err := hub.SetShellList(ctx, customFirst("/bin/zsh", "-l", "-c")); err != nil {
		t.Fatalf("set shells: %v", err)
	}
	var paths, encoded string
	if err := hub.writer.QueryRowContext(ctx, "SELECT paths, args FROM launch_shells WHERE kind = 'custom'").Scan(&paths, &encoded); err != nil {
		t.Fatalf("read encoded custom shell: %v", err)
	}
	if paths != `["/bin/zsh"]` || encoded != `["-l","-c"]` {
		t.Fatalf("encoded custom shell = %q %q", paths, encoded)
	}
}

// With no data encryption key loaded, every secret path degrades to a clear
// error rather than panicking or writing plaintext, and the hub still opens.
func TestSecretPathsDegradeWithoutADEK(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, err := openTest(ctx, freshDatabase(t), nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatalf("a hub with no key must still open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ImportSSHKey(ctx, 0, "test", sshTestMaterial(t), nil); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("ImportSSHKey = %v, want ErrSecretsUnavailable", err)
	}
	if _, err := store.SetProjectCredential(ctx, "tok", ProjectCredentialMeta{
		ProjectID: testProject(t, store, "acme/x"), Repo: "acme/x", Valid: true,
	}); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("SetProjectCredential = %v, want ErrSecretsUnavailable", err)
	}
	if _, err := store.SaveGithub(ctx, 0, GithubPAT, "ghp_x", "an-operator", ""); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("LinkGithub = %v, want ErrSecretsUnavailable", err)
	}
	if _, err := store.SetRegistryCredential(ctx, "dhi.io", "docker-user", "dckr_pat_x"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("SetRegistryCredential = %v, want ErrSecretsUnavailable", err)
	}

	// A status read that touches no secret still works: the hub runs.
	if _, err := store.SSHSettings(ctx); err != nil {
		t.Errorf("SSHSettings without a key: %v", err)
	}
}

func TestRegistryCredentialIsEncryptedAndStatusOnly(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	const token = "dckr_pat_secret-registry-token"
	status, err := store.SetRegistryCredential(ctx, "dhi.io", "docker-user", token)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if status.Host != "dhi.io" || status.Username != "docker-user" {
		t.Fatalf("status = %+v, want the configured pair", status)
	}

	read, err := store.RegistryCredentialStatuses(ctx)
	if err != nil {
		t.Fatalf("read statuses: %v", err)
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode statuses: %v", err)
	}
	if strings.Contains(string(encoded), token) {
		t.Fatalf("status exposed the PAT: %s", encoded)
	}

	var stored string
	if err := store.writer.QueryRowContext(ctx, "SELECT token FROM registry_credentials WHERE host = 'dhi.io'").Scan(&stored); err != nil {
		t.Fatalf("read raw token: %v", err)
	}
	if stored == token || strings.Contains(stored, "secret-registry-token") {
		t.Fatal("the DHI PAT was stored in plaintext")
	}

	opened, present, err := store.decryptSecret(stored)
	if err != nil || !present {
		t.Fatalf("decrypt raw token: %v (present %v)", err, present)
	}
	if opened != token {
		t.Fatal("encrypted column did not contain the submitted token")
	}
}

func TestRegistryCredentialsReplaceClearAndStayApart(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	if _, err := store.SetRegistryCredential(ctx, "dhi.io", "first-user", "first-token"); err != nil {
		t.Fatalf("set first: %v", err)
	}
	if _, err := store.SetRegistryCredential(ctx, "dhi.io", "second-user", "second-token"); err != nil {
		t.Fatalf("set second: %v", err)
	}
	if _, err := store.SetRegistryCredential(ctx, "ghcr.io", "other-user", "other-token"); err != nil {
		t.Fatalf("set the other host: %v", err)
	}

	var username, stored string
	if err := store.writer.QueryRowContext(
		ctx, "SELECT username, token FROM registry_credentials WHERE host = 'dhi.io'",
	).Scan(&username, &stored); err != nil {
		t.Fatalf("read replacement: %v", err)
	}
	token, present, err := store.decryptSecret(stored)
	if err != nil || !present {
		t.Fatalf("decrypt replacement: %v (present %v)", err, present)
	}
	if username != "second-user" || token != "second-token" {
		t.Fatalf("credential = %q / %q, want only the second pair", username, token)
	}

	// No suffix or subdomain matches: the host is the key, byte for byte.
	if _, _, present, err := store.RegistryCredential(ctx, "sub.dhi.io"); err != nil || present {
		t.Fatalf("a subdomain matched: present %v err %v", present, err)
	}
	if _, _, present, err := store.RegistryCredential(ctx, "hi.io"); err != nil || present {
		t.Fatalf("a suffix matched: present %v err %v", present, err)
	}

	if err := store.ClearRegistryCredential(ctx, "dhi.io"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	statuses, err := store.RegistryCredentialStatuses(ctx)
	if err != nil || len(statuses) != 1 || statuses[0].Host != "ghcr.io" {
		t.Fatalf("after clear = %+v, err %v — the other host must stand", statuses, err)
	}
	if err := store.ClearRegistryCredential(ctx, "dhi.io"); err != nil {
		t.Fatalf("clear again: %v", err)
	}
}

// TestRegistryCredentialIsTheInternalRead proves the one path that reads the
// pair back: the hub delivering it to a topic's owning node to pull from that
// exact host. It is not on any operator route; the status read above never
// selects a token.
func TestRegistryCredentialIsTheInternalRead(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	// A hub with no credential configured: absent, not an error.
	if _, _, present, err := store.RegistryCredential(ctx, "dhi.io"); err != nil || present {
		t.Fatalf("RegistryCredential with none = present %v, err %v, want absent", present, err)
	}

	const token = "dckr_pat_the-delivery-read"
	if _, err := store.SetRegistryCredential(ctx, "dhi.io", "docker-user", token); err != nil {
		t.Fatalf("set: %v", err)
	}

	username, got, present, err := store.RegistryCredential(ctx, "dhi.io")
	if err != nil {
		t.Fatalf("read the pair: %v", err)
	}
	if !present || username != "docker-user" || got != token {
		t.Fatalf("RegistryCredential = %q, matches %v, present %v; want the stored pair",
			username, got == token, present)
	}
}

// The two kinds are wire values, not internal names: web/src/api/types.ts
// spells them out as a union of literals, so swapping what the constants hold
// would break the hub with nothing in Go noticing. Pinned here, both of them,
// against the strings themselves.
func TestTheTokenKindsAreTheStringsTheHubIsServed(t *testing.T) {
	t.Parallel()

	if ProjectTokenClassic != "classic" {
		t.Errorf("classic = %q, want \"classic\"", ProjectTokenClassic)
	}
	if ProjectTokenFineGrained != "fine-grained" {
		t.Errorf("fine-grained = %q, want \"fine-grained\"", ProjectTokenFineGrained)
	}
}

func TestAProjectTokenRoundTripsAsMetaOnly(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	const token = "github_pat_11ABCDE_secretsecretsecret"
	meta := ProjectCredentialMeta{
		ProjectID: testProject(t, store, "acme/payments-api"), Repo: "acme/payments-api", Login: "an-operator", Last4: "cret",
		Kind: ProjectTokenFineGrained,
		Read: true, Write: true, PR: true,
		Expiry: "2026-12-31T00:00:00.000Z", Valid: true,
	}

	stored, err := store.SetProjectCredential(ctx, token, meta)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if stored.UpdatedAt == "" {
		t.Fatal("the store did not stamp the update")
	}

	read, present, err := store.ProjectCredential(ctx, testProject(t, store, "acme/payments-api"))
	if err != nil || !present {
		t.Fatalf("read it back: %v (present %v)", err, present)
	}
	if read.Login != "an-operator" || read.Last4 != "cret" ||
		read.Kind != ProjectTokenFineGrained ||
		!read.Read || !read.Write || !read.PR || !read.Valid {
		t.Fatalf("meta = %+v, want what was stored", read)
	}
	if read.Expiry != "2026-12-31T00:00:00.000Z" {
		t.Fatalf("expiry = %q, want what was stored", read.Expiry)
	}

	// The token is write-only: nothing the store reads back carries it.
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if strings.Contains(string(encoded), token) || strings.Contains(string(encoded), "secretsecret") {
		t.Fatalf("the token came back: %s", encoded)
	}
}

// TestProjectCredentialTokenIsTheInternalRead proves the one path that reads the
// token value back: the hub delivering it to a node. It is deliberately separate
// from ProjectCredential, which never carries the token.
func TestProjectCredentialTokenIsTheInternalRead(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	const token = "github_pat_11ABCDE_theclonecredential"
	if _, err := store.SetProjectCredential(ctx, token, ProjectCredentialMeta{
		ProjectID: testProject(t, store, "acme/widgets"), Repo: "acme/widgets", Login: "an-operator", Last4: "tial", Read: true, Valid: true,
	}); err != nil {
		t.Fatalf("set: %v", err)
	}

	got, present, err := store.ProjectCredentialToken(ctx, testProject(t, store, "acme/widgets"))
	if err != nil || !present {
		t.Fatalf("read the token: %v (present %v)", err, present)
	}
	if got != token {
		t.Fatalf("token = %q, want the one stored", got)
	}
}

// TestProjectCredentialTokenTreatsInvalidAsAbsent: a token GitHub rejected when
// it was saved is no credential to clone with, so the internal read reports it
// absent — the same answer a repo with no token gets, and the node fails
// preparation the same way for both.
func TestProjectCredentialTokenTreatsInvalidAsAbsent(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	if _, err := store.SetProjectCredential(ctx, "github_pat_rejected", ProjectCredentialMeta{
		ProjectID: testProject(t, store, "acme/broken"), Repo: "acme/broken", Valid: false,
	}); err != nil {
		t.Fatalf("set: %v", err)
	}

	_, present, err := store.ProjectCredentialToken(ctx, testProject(t, store, "acme/broken"))
	if err != nil {
		t.Fatalf("read an invalid token: %v", err)
	}
	if present {
		t.Fatal("an invalid credential came back present")
	}

	// And a repo nobody configured is absent, not an error.
	_, present, err = store.ProjectCredentialToken(ctx, testProject(t, store, "acme/nothing"))
	if err != nil {
		t.Fatalf("read a repo with no token: %v", err)
	}
	if present {
		t.Fatal("a repository with no token came back present")
	}
}

func TestAProjectWithNoTokenIsAbsentRatherThanAnError(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	_, present, err := store.ProjectCredential(ctx, testProject(t, store, "acme/nothing"))
	if err != nil {
		t.Fatalf("read a repo with no token: %v", err)
	}
	if present {
		t.Fatal("a repository with no token came back present")
	}
}

func TestSettingAProjectTokenReplacesThePrevious(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	repo := "acme/payments-api"
	if _, err := store.SetProjectCredential(ctx, "old", ProjectCredentialMeta{
		ProjectID: testProject(t, store, repo), Repo: repo, Last4: "d123", Write: false, Valid: true,
	}); err != nil {
		t.Fatalf("set first: %v", err)
	}
	if _, err := store.SetProjectCredential(ctx, "new", ProjectCredentialMeta{
		ProjectID: testProject(t, store, repo), Repo: repo, Last4: "w456", Write: true, Valid: true,
	}); err != nil {
		t.Fatalf("set second: %v", err)
	}

	read, present, err := store.ProjectCredential(ctx, testProject(t, store, repo))
	if err != nil || !present {
		t.Fatalf("read: %v (present %v)", err, present)
	}
	if read.Last4 != "w456" || !read.Write {
		t.Fatalf("meta = %+v, want the second token's", read)
	}
}

func TestClearingAProjectTokenLeavesNone(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)

	repo := "acme/payments-api"
	if _, err := store.SetProjectCredential(ctx, "t", ProjectCredentialMeta{
		ProjectID: testProject(t, store, repo), Repo: repo, Valid: true,
	}); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := store.ClearProjectCredential(ctx, testProject(t, store, repo)); err != nil {
		t.Fatalf("clear: %v", err)
	}

	_, present, err := store.ProjectCredential(ctx, testProject(t, store, repo))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if present {
		t.Fatal("a cleared token was still present")
	}
}
