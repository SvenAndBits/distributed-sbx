package oauthgrant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// testGrant is one topic's grant of the test catalog's one service, spelled as
// the node spells it on the wire.
const testGrant = "tpc_test/claude"

func TestBrokerShutdownReleasesActiveNativeLease(t *testing.T) {
	const shutdownTimeout = 5 * time.Second
	for _, shutdown := range []string{"cancel", "close"} {
		t.Run(shutdown, func(t *testing.T) {
			path := nativeDatabase(t)
			nativeLogin(t, path, "private-access", true)
			store, _, id := boundNativeStore(t, path)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			socket := filepath.Join(t.TempDir(), "oauth.sock")
			broker, err := Listen(ctx, socket, store, testSentinels(t), testMinted(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = broker.Close() })
			serveCtx, stopServe := context.WithCancel(ctx)
			defer stopServe()
			served := make(chan error, 1)
			go func() { served <- broker.Serve(serveCtx) }()
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if deadline, ok := t.Deadline(); ok {
				if err := conn.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
			}
			if err := json.NewEncoder(conn).Encode(Request{Action: actionAcquire, GrantID: id}); err != nil {
				t.Fatal(err)
			}
			decoder := json.NewDecoder(conn)
			var response Response
			if err := decoder.Decode(&response); err != nil {
				t.Fatal(err)
			}
			if response.Error != "" || response.Generation == 0 || response.Access != "private-access" {
				t.Fatal("native lease was not acquired")
			}
			// Measure shutdown only after the native read and lease acquisition
			// precondition completes; filesystem setup is not part of shutdown.
			shutdownCtx, stopShutdown := context.WithTimeout(ctx, shutdownTimeout)
			defer stopShutdown()
			deadline, _ := shutdownCtx.Deadline()
			if err := conn.SetReadDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			if shutdown == "cancel" {
				stopServe()
			} else if err := broker.Close(); err != nil {
				t.Fatal(err)
			}
			if err := decoder.Decode(&response); !errors.Is(err, io.EOF) {
				t.Fatalf("shutdown did not close leased connection: %v", err)
			}
			select {
			case err := <-served:
				if err != nil {
					t.Fatal(err)
				}
			case <-shutdownCtx.Done():
				t.Fatal("broker did not stop after shutdown")
			}
			loaded := make(chan error, 1)
			go func() { _, err := store.Load(shutdownCtx, id); loaded <- err }()
			select {
			case err := <-loaded:
				if err != nil {
					t.Fatal(err)
				}
			case <-shutdownCtx.Done():
				t.Fatal("shutdown did not release the native lease lock")
			}
		})
	}
}

func testSentinels(t *testing.T) *SentinelStore {
	t.Helper()
	store, err := NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func testMinted(t *testing.T) *MintStore {
	t.Helper()
	store, err := NewMintStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestBrokerUnixSocketLoadAndConcurrentStaleCommits(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"},"kept":true}`)
	socket := filepath.Join(t.TempDir(), "oauth.sock")
	broker, err := Listen(t.Context(), socket, store, testSentinels(t), testMinted(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	served := make(chan error, 1)
	go func() { served <- broker.Serve(ctx) }()

	info, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o; want 600", info.Mode().Perm())
	}
	loaded := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant})
	if loaded.Error != "" || loaded.Access != "access" || loaded.Refresh != "refresh" {
		t.Fatalf("load response: %+v", loaded)
	}

	start := make(chan struct{})
	type result struct {
		response Response
		err      error
	}
	responses := make(chan result, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for i := range 2 {
		go func() {
			ready.Done()
			<-start
			response, err := request(socket, Request{
				Action: actionCommit, GrantID: testGrant, Generation: loaded.Generation,
				Access: "new-access-" + string(rune('a'+i)), Refresh: "new-refresh-" + string(rune('a'+i)),
			})
			responses <- result{response: response, err: err}
		}()
	}
	ready.Wait()
	close(start)
	firstResult, secondResult := <-responses, <-responses
	if firstResult.err != nil || secondResult.err != nil {
		t.Fatalf("concurrent requests failed: %v, %v", firstResult.err, secondResult.err)
	}
	first, second := firstResult.response, secondResult.response
	conflicts := 0
	for _, response := range []Response{first, second} {
		if response.Conflict {
			conflicts++
			if response.OK == nil || *response.OK || response.Generation != 0 {
				t.Fatalf("conflict response: %+v", response)
			}
		} else if response.Error != "" || response.OK == nil || !*response.OK || response.Generation == 0 || response.Access != "" || response.Refresh != "" {
			t.Fatalf("commit response: %+v", response)
		}
	}
	if conflicts != 1 {
		t.Fatalf("conflicts = %d; want one; responses %+v %+v", conflicts, first, second)
	}

	unknown := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: "tpc_test/unknown"})
	if unknown.Error != "grant_unavailable" || unknown.Access != "" || unknown.Refresh != "" {
		t.Fatalf("unknown grant response: %+v", unknown)
	}
	// A grant id the node never minted: the topic half is what tells two
	// sandboxes of one provider apart, so an id without one is not a grant this
	// broker can answer for rather than a grant it cannot find.
	untopiced := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: "claude"})
	if untopiced.Error != "invalid_request" || untopiced.Access != "" {
		t.Fatalf("grant id without a topic: %+v", untopiced)
	}
	malformed := rawBrokerRequest(t, socket, "not json\n")
	if malformed.Error != "invalid_request" || malformed.Access != "" || malformed.Refresh != "" {
		t.Fatalf("malformed request response: %+v", malformed)
	}

	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

func TestBrokerWireShapeMatchesFork(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"}}`)
	broker := &Broker{store: store, sentinels: testSentinels(t), minted: testMinted(t)}
	loaded := broker.handle(t.Context(), Request{Action: actionLoad, GrantID: testGrant})
	body, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"access":"access","refresh":"refresh","generation":`+fmt.Sprint(loaded.Generation)+
		`,"access_sentinel":"`+loaded.AccessSentinel+`","refresh_sentinel":"`+loaded.RefreshSentinel+`"}` {
		t.Fatalf("load wire = %s", got)
	}
	if loaded.AccessSentinel == "" || loaded.RefreshSentinel == "" ||
		loaded.AccessSentinel == loaded.RefreshSentinel {
		t.Fatalf("load sentinels = %q %q", loaded.AccessSentinel, loaded.RefreshSentinel)
	}
	committed := broker.handle(t.Context(), Request{
		Action: actionCommit, GrantID: testGrant, Generation: loaded.Generation,
		Access: "rotated-access", Refresh: "rotated-refresh",
	})
	body, err = json.Marshal(committed)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"ok":true,"generation":`+fmt.Sprint(committed.Generation)+
		`,"access_sentinel":"`+committed.AccessSentinel+`","refresh_sentinel":"`+committed.RefreshSentinel+`"}` {
		t.Fatalf("commit wire = %s", got)
	}
	// An opaque service's sentinels never change: they say nothing about the
	// token, so a rotation cannot make them wrong.
	if committed.AccessSentinel != loaded.AccessSentinel || committed.RefreshSentinel != loaded.RefreshSentinel {
		t.Fatalf("opaque sentinels changed on commit: %q %q then %q %q",
			loaded.AccessSentinel, loaded.RefreshSentinel,
			committed.AccessSentinel, committed.RefreshSentinel)
	}
	conflict := broker.handle(t.Context(), Request{
		Action: actionCommit, GrantID: testGrant, Generation: loaded.Generation,
		Access: "stale-access", Refresh: "stale-refresh",
	})
	body, err = json.Marshal(conflict)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"ok":false,"conflict":true}` {
		t.Fatalf("conflict wire = %s", got)
	}
}

func TestBrokerAcquireSerializesRefreshTransactions(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"}}`)
	socket := filepath.Join(t.TempDir(), "oauth.sock")
	broker, err := Listen(t.Context(), socket, store, testSentinels(t), testMinted(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	acquiring := make(chan struct{}, 2)
	broker.beforeLeaseAcquire = func() { acquiring <- struct{}{} }
	go func() { _ = broker.Serve(t.Context()) }()

	first := openLease(t, socket)
	<-acquiring
	defer first.Close() //nolint:errcheck // test cleanup
	secondReady := make(chan Response, 1)
	go func() {
		var dialer net.Dialer
		conn, err := dialer.DialContext(t.Context(), "unix", socket)
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck // test helper
		_ = json.NewEncoder(conn).Encode(Request{Action: actionAcquire, GrantID: testGrant})
		var response Response
		_ = json.NewDecoder(conn).Decode(&response)
		secondReady <- response
	}()
	// Synchronize with the broker goroutine immediately before it attempts the
	// held source lock, rather than assuming a client write has been scheduled.
	<-acquiring
	select {
	case <-secondReady:
		t.Fatal("second acquire completed while the first lease was held")
	default:
	}
	if err := json.NewEncoder(first).Encode(Request{
		Action: actionCommit, GrantID: testGrant, Generation: first.response.Generation,
		Access: "new-access", Refresh: "new-refresh",
	}); err != nil {
		t.Fatal(err)
	}
	var committed Response
	if err := first.decoder.Decode(&committed); err != nil {
		t.Fatal(err)
	}
	if committed.OK == nil || !*committed.OK {
		t.Fatalf("commit = %+v", committed)
	}
	select {
	case second := <-secondReady:
		if second.Access != "new-access" || second.Refresh != "new-refresh" {
			t.Fatalf("second acquire = %+v", second)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

type lease struct {
	net.Conn
	decoder *json.Decoder
	// line is the acquire answer as it came off the socket, for a test that
	// has to see which fields were written rather than which decoded.
	line     []byte
	response Response
}

func openLease(t *testing.T, socket string) *lease {
	t.Helper()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	// The answer is read as a line first and decoded from those bytes, so a
	// test can see which fields the broker actually wrote: a decode into
	// Response cannot tell an absent field from an empty one, and the three
	// fields the runtime requires are the three `omitempty` drops for the empty
	// grant. The reader is then the lease's, so the commit answer is decoded
	// from what this one buffered rather than lost.
	reader := bufio.NewReader(conn)
	decoder := json.NewDecoder(reader)
	if err := json.NewEncoder(conn).Encode(Request{Action: actionAcquire, GrantID: testGrant}); err != nil {
		t.Fatal(err)
	}
	line, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	result := &lease{Conn: conn, decoder: decoder, line: line}
	if err := json.Unmarshal(line, &result.response); err != nil {
		t.Fatal(err)
	}
	return result
}

func brokerRequest(t *testing.T, socket string, requestBody Request) Response {
	t.Helper()
	response, err := request(socket, requestBody)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func request(socket string, request Request) (Response, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(context.Background(), "unix", socket)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close() //nolint:errcheck // request result is primary
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return Response{}, err
	}
	var response Response
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&response); err != nil {
		return Response{}, err
	}
	return response, nil
}

func rawBrokerRequest(t *testing.T, socket, body string) Response {
	t.Helper()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // response decoding is primary
	if _, err := fmt.Fprint(conn, body); err != nil {
		t.Fatal(err)
	}
	var response Response
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response
}

// jwtStore is the store a `tokenShape: jwt` service gets: the same credential
// file the rest of these tests use, catalogued as a provider whose tokens the
// guest decodes.
func jwtStore(t *testing.T, access, refresh string) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	file := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": access, "refreshToken": refresh},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := &sandbox.Catalog{Services: map[string]sandbox.Service{
		"claude": {OAuth: &sandbox.OAuthService{
			TokenShape: sandbox.TokenShapeJWT,
			Source: &sandbox.GrantFile{
				Path: "~/.claude/.credentials.json", Object: "claudeAiOauth",
				Access: "accessToken", Refresh: "refreshToken",
			},
		}},
	}}
	store, err := NewStore(catalog, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, file
}

// TestBrokerRemintsJWTSentinelsOnCommit: the runtime learns its sentinels from
// the broker rather than from the boot config, because a JWT sentinel mirrors
// the claims of the token it stands for and a refresh moves those claims. The
// commit that rotates the grant is the answer that carries the new pair.
func TestBrokerRemintsJWTSentinelsOnCommit(t *testing.T) {
	before := Grant{Access: brokerJWT(t, `{"exp":1}`), Refresh: brokerJWT(t, `{"exp":2}`)}
	after := Grant{Access: brokerJWT(t, `{"exp":3}`), Refresh: brokerJWT(t, `{"exp":4}`)}
	// mirrors is the oracle below, and it answers true for anything that is not
	// a JWT this can mirror — so the fixtures have to be ones that are, or
	// every assertion made with it passes vacuously.
	for _, token := range []string{before.Access, before.Refresh, after.Access, after.Refresh} {
		if _, _, why := jwtClaims(token); why != "" {
			t.Fatalf("precondition: the fixture token must be a JWT a sentinel can mirror: %s", why)
		}
	}
	store, _ := jwtStore(t, before.Access, before.Refresh)
	sentinels := testSentinels(t)
	socket := filepath.Join(t.TempDir(), "oauth.sock")
	broker, err := Listen(t.Context(), socket, store, sentinels, testMinted(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	go func() { _ = broker.Serve(t.Context()) }()

	loaded := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant})
	if loaded.Error != "" || loaded.Access != before.Access {
		t.Fatalf("load = %+v", loaded)
	}
	if !mirrors(loaded.AccessSentinel, before.Access) || !mirrors(loaded.RefreshSentinel, before.Refresh) {
		t.Fatalf("load sentinels %q %q do not mirror the grant on disk",
			loaded.AccessSentinel, loaded.RefreshSentinel)
	}

	// The acquire half of the protocol carries them too: it is the answer a
	// refreshing runtime actually reads.
	held := openLease(t, socket)
	defer held.Close() //nolint:errcheck // test cleanup
	if held.response.AccessSentinel != loaded.AccessSentinel {
		t.Errorf("acquire sentinel = %q; want the pair load reported, %q",
			held.response.AccessSentinel, loaded.AccessSentinel)
	}
	if err := json.NewEncoder(held).Encode(Request{
		Action: actionCommit, GrantID: testGrant, Generation: held.response.Generation,
		Access: after.Access, Refresh: after.Refresh,
	}); err != nil {
		t.Fatal(err)
	}
	var committed Response
	if err := held.decoder.Decode(&committed); err != nil {
		t.Fatal(err)
	}
	if committed.OK == nil || !*committed.OK {
		t.Fatalf("commit = %+v", committed)
	}
	if committed.AccessSentinel == loaded.AccessSentinel {
		t.Error("the commit reported the sentinel minted for the token it replaced")
	}
	if !mirrors(committed.AccessSentinel, after.Access) || !mirrors(committed.RefreshSentinel, after.Refresh) {
		t.Fatalf("commit sentinels %q %q do not mirror the rotated grant",
			committed.AccessSentinel, committed.RefreshSentinel)
	}
	if strings.Contains(committed.AccessSentinel, strings.Split(after.Access, ".")[2]) {
		t.Error("the reported sentinel carries the real signature")
	}
	// Persisted, not merely returned: the next VM to boot on this topic is
	// seeded from the file, and a seed that disagreed with the runtime would
	// hand the guest a placeholder nothing substitutes.
	stored, err := sentinels.For("tpc_test", "claude", sandbox.TokenShapeJWT, after)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Access != committed.AccessSentinel || stored.Refresh != committed.RefreshSentinel {
		t.Fatalf("stored %+v; the broker reported %q %q",
			stored, committed.AccessSentinel, committed.RefreshSentinel)
	}
}

func brokerJWT(t *testing.T, payload string) string {
	t.Helper()
	encode := func(segment string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(segment))
	}
	return encode(`{"alg":"RS256"}`) + "." + encode(payload) + "." +
		base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x17}, 32))
}

// TestBrokerMintsOverTheUnixSocket is the mint path end to end at the seam the
// runtime uses: a secret an endpoint handed the guest goes in, a sentinel comes
// back, and every later load carries the pair so a connection opened after the
// one that minted it still substitutes the real value upstream.
func TestBrokerMintsOverTheUnixSocket(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"}}`)
	stateDir := t.TempDir()
	sentinels, err := NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	minted, err := NewMintStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "oauth.sock")
	broker, err := Listen(t.Context(), socket, store, sentinels, minted)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	go func() { _ = broker.Serve(t.Context()) }()

	// Before the mint, the grant carries nothing — asserted so the check after
	// it cannot pass for a reason that has nothing to do with the mint.
	before := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant})
	if len(before.Minted) != 0 {
		t.Fatalf("precondition: a fresh grant reports %+v as minted", before.Minted)
	}

	response := brokerRequest(t, socket, Request{
		Action: actionMint, GrantID: testGrant, Value: "sk-ant-api03-the-real-key",
	})
	if response.OK == nil || !*response.OK || response.Sentinel == "" {
		t.Fatalf("mint = %+v", response)
	}
	sentinel := response.Sentinel
	if strings.Contains(sentinel, "sk-ant") {
		t.Fatalf("the sentinel carries the secret: %q", sentinel)
	}
	// It may not overlap the token sentinels either: the runtime substitutes
	// one at a time, and an overlapping pair leaves the other half-replaced.
	for _, other := range []string{before.AccessSentinel, before.RefreshSentinel} {
		if overlaps(sentinel, other) {
			t.Errorf("the minted sentinel %q overlaps the token sentinel %q", sentinel, other)
		}
	}

	after := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant})
	if len(after.Minted) != 1 || after.Minted[0].Sentinel != sentinel ||
		after.Minted[0].Value != "sk-ant-api03-the-real-key" {
		t.Fatalf("load after a mint = %+v; want the pair", after.Minted)
	}
	// An acquire is the other answer the runtime adopts minted secrets from: a
	// connection that opens a refresh lease has to substitute them too.
	lease := openLease(t, socket)
	defer lease.Close() //nolint:errcheck // test cleanup
	if len(lease.response.Minted) != 1 || lease.response.Minted[0].Sentinel != sentinel {
		t.Fatalf("acquire = %+v; want the minted pair", lease.response.Minted)
	}

	// A restart of the store — the node process that answers the next load is
	// not the one that wrote the file.
	restarted, err := NewMintStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	held, err := restarted.For("tpc_test", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].Sentinel != sentinel {
		t.Fatalf("after a restart the store holds %+v", held)
	}

	// The bound, refused over the wire with `ok: false` — which the runtime
	// reads as fail-closed, so the login fails rather than the key reaching the
	// guest.
	for i := 1; i < MaxMintedPerGrant; i++ {
		filled := brokerRequest(t, socket, Request{
			Action: actionMint, GrantID: testGrant,
			Value: fmt.Sprintf("sk-ant-api03-key-%02d", i),
		})
		if filled.OK == nil || !*filled.OK {
			t.Fatalf("mint %d of %d = %+v", i+1, MaxMintedPerGrant, filled)
		}
	}
	refused := brokerRequest(t, socket, Request{
		Action: actionMint, GrantID: testGrant, Value: "sk-ant-api03-one-too-many",
	})
	if refused.OK == nil || *refused.OK || refused.Sentinel != "" || refused.Error != "mint_limit" {
		t.Fatalf("the mint past the bound = %+v", refused)
	}
}

// TestBrokerRefusesAMintItCannotAnswerFor: an id the node never minted, a
// service the catalog does not know, and a response with no secret in it are
// all refused with `ok: false` rather than answered with a sentinel — the
// runtime writes what it is given into a response body and forwards it.
func TestBrokerRefusesAMintItCannotAnswerFor(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"}}`)
	broker := &Broker{store: store, sentinels: testSentinels(t), minted: testMinted(t)}
	for _, tc := range []struct {
		name    string
		request Request
		want    string
	}{
		{"a grant id with no topic", Request{Action: actionMint, GrantID: "claude", Value: "sk-ant-key"}, "invalid_request"},
		{"a service the catalog does not know", Request{Action: actionMint, GrantID: "tpc_test/unknown", Value: "sk-ant-key"}, "grant_unavailable"},
		{"a response with no secret", Request{Action: actionMint, GrantID: testGrant, Value: ""}, "invalid_request"},
		{"a value too large to be a secret", Request{
			Action: actionMint, GrantID: testGrant,
			Value: strings.Repeat("k", MaxMintedValueBytes+1),
		}, "mint_too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := broker.handle(t.Context(), tc.request)
			if response.Sentinel != "" {
				t.Fatalf("a refused mint named a sentinel: %+v", response)
			}
			if response.Error != tc.want {
				t.Fatalf("error = %q; want %q", response.Error, tc.want)
			}
			// Every refusal, including one for an id nothing could look up. The
			// runtime's mint response has no default for `ok`, so a reply
			// carrying only `error` fails to decode rather than failing closed
			// with a reason.
			if response.OK == nil || *response.OK {
				t.Fatalf("ok = %v; the runtime fails closed on ok:false", response.OK)
			}
		})
	}
}

// TestBrokerMintWireShapeMatchesFork pins both halves of the mint exchange to
// what the fork actually serializes and deserializes: `MintRequest` on the way
// in, `MintResponse` on the way out, and `minted` on a load.
func TestBrokerMintWireShapeMatchesFork(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"}}`)
	broker := &Broker{store: store, sentinels: testSentinels(t), minted: testMinted(t)}

	// The request the fork writes, decoded by this side's own type.
	var request Request
	if err := json.Unmarshal([]byte(
		`{"action":"mint","grant_id":"tpc_test/claude","field":"raw_key","value":"sk-ant-the-key"}`,
	), &request); err != nil {
		t.Fatal(err)
	}
	// `field` is on the wire and deliberately not on this struct: nothing here
	// reads it, and encoding/json drops what it is not asked for.
	if request.Action != actionMint || request.GrantID != testGrant ||
		request.Value != "sk-ant-the-key" {
		t.Fatalf("decoded mint request = %+v", request)
	}

	response := broker.handle(t.Context(), request)
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"ok":true,"sentinel":"`+response.Sentinel+`"}` {
		t.Fatalf("mint wire = %s", got)
	}

	loaded := broker.handle(t.Context(), Request{Action: actionLoad, GrantID: testGrant})
	body, err = json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"access":"access","refresh":"refresh","generation":`+
		fmt.Sprint(loaded.Generation)+`,"access_sentinel":"`+loaded.AccessSentinel+
		`","refresh_sentinel":"`+loaded.RefreshSentinel+
		`","minted":[{"sentinel":"`+response.Sentinel+`","value":"sk-ant-the-key"}]}` {
		t.Fatalf("load wire = %s", got)
	}

	// A commit carries no minted list: the fork's CommitResponse has no field
	// for one, and a key nobody reads is a key that will drift.
	committed := broker.handle(t.Context(), Request{
		Action: actionCommit, GrantID: testGrant, Generation: loaded.Generation,
		Access: "rotated-access", Refresh: "rotated-refresh",
	})
	if committed.Minted != nil {
		t.Fatalf("commit carries a minted list: %+v", committed.Minted)
	}
}

// TestBrokerAnswersAFirstLoginOnANodeWithNoHostGrant is SBX-11.2 at the seam
// the guest actually meets. A node whose operator has never logged the harness
// in on the host has no credential document, and until this the broker answered
// `grant_unavailable` there — a response the runtime cannot deserialize, so it
// drops the TLS connection and the guest sees "Socket is closed" for every
// request to the provider, the login included.
//
// Both actions are driven over the real socket, because they are two code
// paths: `load` opens every relevant connection and `acquire` runs the token
// endpoint's exchange. The commit at the end of the lease is the login landing
// on the node, and after it the host document is there.
func TestBrokerAnswersAFirstLoginOnANodeWithNoHostGrant(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "oauth.sock")
	broker, err := Listen(t.Context(), socket, store, testSentinels(t), testMinted(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	go func() { _ = broker.Serve(t.Context()) }()

	loaded := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant})
	if loaded.Error != "" || loaded.Access != "" || loaded.Refresh != "" || loaded.Generation != 0 {
		t.Fatalf("load on a node with no host grant = %+v; want the empty grant at generation 0", loaded)
	}
	if loaded.AccessSentinel == "" || loaded.RefreshSentinel == "" {
		t.Fatalf("load = %+v; the guest is holding sentinels and the runtime adopts them from here", loaded)
	}

	// Read as bytes, not through Response: the three fields the runtime
	// requires are the three `omitempty` drops for the empty grant, and a
	// decode into the sender's own struct cannot tell an absent field from an
	// empty one. This is the acquire half of TestTheEmptyGrantsWireShapeMatchesFork.
	held := openLease(t, socket)
	defer held.Close() //nolint:errcheck // test cleanup
	var answered map[string]json.RawMessage
	if err := json.Unmarshal(held.line, &answered); err != nil {
		t.Fatalf("acquire line %q: %v", held.line, err)
	}
	for _, field := range []string{"access", "refresh", "generation"} {
		if _, written := answered[field]; !written {
			t.Fatalf("acquire on a node with no host grant wrote %s; the runtime requires %q", held.line, field)
		}
	}
	if held.response.Error != "" || held.response.Access != "" || held.response.Generation != 0 {
		t.Fatalf("acquire on a node with no host grant = %+v; want the empty grant at generation 0", held.response)
	}
	expiresAt := uint64(1774000000000)
	if err := json.NewEncoder(held).Encode(Request{
		Action: actionCommit, GrantID: testGrant, Generation: held.response.Generation,
		Access: "login-access", Refresh: "login-refresh", ExpiresAt: &expiresAt,
		Scope: "user:inference user:profile",
	}); err != nil {
		t.Fatal(err)
	}
	var committed Response
	if err := held.decoder.Decode(&committed); err != nil {
		t.Fatal(err)
	}
	if committed.OK == nil || !*committed.OK || committed.Conflict || committed.Generation == 0 {
		t.Fatalf("commit of the first login = %+v", committed)
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("the first login created no host document: %v", err)
	}
	if !strings.Contains(string(body), "login-access") || !strings.Contains(string(body), "login-refresh") {
		t.Fatalf("host document after the first login = %s", body)
	}
	// The scopes the runtime forwarded off the token response. A document
	// without them is one Claude Code reads as not logged in, so a login that
	// created one would still leave every later topic prompting.
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("the created document is not complete JSON: %s", body)
	}
	object := document["claudeAiOauth"].(map[string]any)
	if got := object["scopes"]; !reflect.DeepEqual(got, []any{"user:inference", "user:profile"}) {
		t.Fatalf("the created document's scopes = %#v", got)
	}
}

// TestTheEmptyGrantsWireShapeMatchesFork is the assertion the bootstrap needs
// and the one its absence cost a CI run. `Response` carries `omitempty` on
// access, refresh and generation, and the empty grant at generation 0 is
// exactly the value all three of those drop — so a load that answered it wrote
// `{"access_sentinel":…,"refresh_sentinel":…}` and the runtime's LoadResponse,
// which takes all three as required fields, could not deserialize it. The guest
// saw the same dropped TLS connection the create path exists to remove.
//
// The second half is why they are not simply written always: an `error` answer
// carrying an empty access, an empty refresh and a generation of 0 would
// deserialize into a perfectly good empty grant, and the runtime would carry on
// where it must fail closed.
func TestTheEmptyGrantsWireShapeMatchesFork(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	broker := &Broker{store: store, sentinels: testSentinels(t), minted: testMinted(t)}

	loaded := broker.handle(t.Context(), Request{Action: actionLoad, GrantID: testGrant})
	body, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"access":"","refresh":"","generation":0,"access_sentinel":"` + loaded.AccessSentinel +
		`","refresh_sentinel":"` + loaded.RefreshSentinel + `"}`
	if got := string(body); got != want {
		t.Fatalf("empty grant wire = %s\nwant %s", got, want)
	}

	unavailable := broker.handle(t.Context(), Request{Action: actionLoad, GrantID: "tpc_test/unknown"})
	body, err = json.Marshal(unavailable)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"error":"grant_unavailable"}` {
		t.Fatalf("unavailable wire = %s; an error must not deserialize into a grant", got)
	}
}

// Broker observations distinguish an unreadable document from a missing login.
// The node turns these observations into deduplicated notice transitions.
func TestBrokerTellsWhatItMadeOfTheCredential(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	socket := filepath.Join(t.TempDir(), "oauth.sock")
	broker, err := Listen(t.Context(), socket, store, testSentinels(t), testMinted(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	type said struct {
		key     string
		service string
		err     error
	}
	told := make(chan said, 8)
	broker.Notify = func(key, service string, err error) { told <- said{key, service, err} }
	go func() { _ = broker.Serve(t.Context()) }()

	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if answer := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant}); answer.Error != "grant_unavailable" {
		t.Fatalf("load of an unreadable document = %+v, want grant_unavailable", answer)
	}
	if got := <-told; got.key != "grant-unavailable:claude" || got.service != "claude" || got.err == nil ||
		!strings.Contains(got.err.Error(), "malformed JSON") {
		t.Fatalf("told %+v, want the service and the reason", got)
	}

	if err := os.WriteFile(file, []byte(`{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if answer := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant}); answer.Error != "" {
		t.Fatalf("load of a readable document = %+v", answer)
	}
	if got := <-told; got.service != "claude" || got.err != nil {
		t.Fatalf("told %+v, want the service served after all", got)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if answer := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: testGrant}); answer.Error != "" {
		t.Fatalf("load with no document = %+v, want the empty grant", answer)
	}
	if got := <-told; got.key != "grant-unavailable:claude" || got.err != nil {
		t.Fatalf("missing login observation = %+v, want healthy empty grant", got)
	}
}
