package oauthgrant

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestSentinelStoreIsStableUniqueAndPermissionSafe(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSentinelStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.For("topic-a", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.For("topic-a", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	otherTopic, err := store.For("topic-b", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	otherService, err := store.For("topic-a", "other", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatalf("sentinels changed: %+v then %+v", first, again)
	}
	if first.Access == first.Refresh || first == otherTopic || first == otherService {
		t.Fatalf("sentinels are not unique: %+v %+v %+v", first, otherTopic, otherService)
	}
	info, err := os.Stat(filepath.Join(dir, SentinelFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("sentinel file mode = %o; want 600", info.Mode().Perm())
	}

	restarted, err := NewSentinelStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	afterRestart, err := restarted.For("topic-a", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if afterRestart != first {
		t.Fatalf("sentinels changed after restart: %+v then %+v", first, afterRestart)
	}
}

func TestSentinelStoreFailsLoudlyOnMalformedFileAndStoresNoTokens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, SentinelFileName)
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSentinelStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.For("topic", "anthropic", sandbox.TokenShapeOpaque, Grant{}); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("malformed file error = %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.For("topic", "anthropic", sandbox.TokenShapeOpaque, Grant{}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "real-access-token") || strings.Contains(string(body), "real-refresh-token") {
		t.Fatalf("test keys appeared in sentinel file: %s", body)
	}
}

func TestSentinelStoreDeletesOnlyTheRequestedTopic(t *testing.T) {
	store, err := NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.For("topic-a", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.For("topic-b", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("topic-a"); err != nil {
		t.Fatal(err)
	}
	newFirst, err := store.For("topic-a", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	keptSecond, err := store.For("topic-b", "anthropic", sandbox.TokenShapeOpaque, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if newFirst == first {
		t.Fatal("deleted topic retained its sentinels")
	}
	if keptSecond != second {
		t.Fatal("deleting one topic changed another topic's sentinels")
	}
}

// jwt builds a token of the shape a provider issues: a base64url header and
// payload carrying real JSON, and a signature that is only bytes to everything
// on this side of the wire.
func jwt(t *testing.T, payload string) string {
	t.Helper()
	encode := func(segment string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(segment))
	}
	signature := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, 32))
	return encode(`{"alg":"RS256","typ":"JWT"}`) + "." + encode(payload) + "." + signature
}

// TestSentinelStoreMintsAJWTShapedSentinel: a client that decodes its access
// token to find the account it is signed in as and when the token dies has to
// keep working behind the proxy, so the sentinel carries the real claims and
// only the signature is a forgery.
func TestSentinelStoreMintsAJWTShapedSentinel(t *testing.T) {
	store, err := NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	access := jwt(t, `{"sub":"acct_9","exp":1774000000}`)
	refresh := jwt(t, `{"sub":"acct_9","typ":"refresh"}`)
	minted, err := store.For("tpc_a", "openai", sandbox.TokenShapeJWT, Grant{Access: access, Refresh: refresh})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ role, sentinel, real string }{
		{"access", minted.Access, access},
		{"refresh", minted.Refresh, refresh},
	} {
		t.Run(tc.role, func(t *testing.T) {
			got := strings.Split(tc.sentinel, ".")
			want := strings.Split(tc.real, ".")
			if len(got) != 3 {
				t.Fatalf("sentinel = %q; want three segments", tc.sentinel)
			}
			if got[0] != want[0] || got[1] != want[1] {
				t.Errorf("header/payload = %q %q; want the real token's %q %q",
					got[0], got[1], want[0], want[1])
			}
			// The claims have to survive a decode, not merely be copied: a
			// client reads them, it does not compare them.
			raw, err := base64.RawURLEncoding.DecodeString(got[1])
			if err != nil {
				t.Fatalf("the sentinel's payload does not decode: %v", err)
			}
			var claims map[string]any
			if err := json.Unmarshal(raw, &claims); err != nil {
				t.Fatalf("the sentinel's payload is not JSON: %v", err)
			}
			if claims["sub"] != "acct_9" {
				t.Errorf("claims = %+v; want the real token's", claims)
			}
			if got[2] == want[2] {
				t.Error("the sentinel carries the real signature")
			}
			if tc.sentinel == tc.real {
				t.Error("the sentinel is the real token")
			}
			if len(tc.sentinel) > MaxSentinelBytes {
				t.Errorf("sentinel is %d bytes; the runtime refuses over %d", len(tc.sentinel), MaxSentinelBytes)
			}
		})
	}
	if minted.Access == minted.Refresh {
		t.Error("the pair is one value; the runtime substitutes on exact bytes")
	}
}

// TestSentinelStoreRemintsAJWTSentinelWhenTheGrantMovesOn: the claims are the
// whole point of the shape, so a sentinel mirroring last week's `exp` would
// send a client into a refresh loop. An opaque pair says nothing and so cannot
// go stale — it is kept, which is the decided rule.
func TestSentinelStoreRemintsAJWTSentinelWhenTheGrantMovesOn(t *testing.T) {
	store, err := NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := Grant{Access: jwt(t, `{"exp":1}`), Refresh: jwt(t, `{"exp":2}`)}
	rotated := Grant{Access: jwt(t, `{"exp":3}`), Refresh: jwt(t, `{"exp":4}`)}

	first, err := store.For("tpc_a", "openai", sandbox.TokenShapeJWT, old)
	if err != nil {
		t.Fatal(err)
	}
	unchanged, err := store.For("tpc_a", "openai", sandbox.TokenShapeJWT, old)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged != first {
		t.Fatalf("the same grant minted twice: %+v then %+v", first, unchanged)
	}
	reminted, err := store.For("tpc_a", "openai", sandbox.TokenShapeJWT, rotated)
	if err != nil {
		t.Fatal(err)
	}
	if reminted == first {
		t.Fatal("the sentinels still mirror the token they no longer stand for")
	}
	claims := strings.Join(strings.Split(rotated.Access, ".")[:2], ".")
	if !strings.HasPrefix(reminted.Access, claims+".") {
		t.Errorf("reminted access = %q; want the rotated token's claims", reminted.Access)
	}

	opaqueFirst, err := store.For("tpc_a", "anthropic", sandbox.TokenShapeOpaque, old)
	if err != nil {
		t.Fatal(err)
	}
	opaqueAgain, err := store.For("tpc_a", "anthropic", sandbox.TokenShapeOpaque, rotated)
	if err != nil {
		t.Fatal(err)
	}
	if opaqueAgain != opaqueFirst {
		t.Errorf("an opaque pair was re-minted on a rotation: %+v then %+v", opaqueFirst, opaqueAgain)
	}
}

// TestSentinelStoreFallsBackToAnOpaqueSentinel: the shape is what the catalog
// says the provider issues, and a provider can be wrong about itself — a node
// with no login yet holds no token at all. Neither is a reason to fail a
// preparation over a placeholder, so the mint falls back to the shape that
// always works.
func TestSentinelStoreFallsBackToAnOpaqueSentinel(t *testing.T) {
	store, err := NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A payload well past the bound: the sentinel would be longer than the
	// runtime accepts, and a boot refused over a placeholder is worse than an
	// opaque one.
	huge := jwt(t, `{"blob":"`+strings.Repeat("x", 2*MaxSentinelBytes)+`"}`)
	for _, tc := range []struct {
		name  string
		grant Grant
	}{
		{"an opaque token", Grant{Access: "sk-ant-not-a-jwt", Refresh: "sk-ant-nor-this"}},
		{"no grant at all", Grant{}},
		{"two segments", Grant{Access: "header.payload", Refresh: "header.payload"}},
		{"claims that are not JSON", Grant{
			Access:  base64.RawURLEncoding.EncodeToString([]byte("nope")) + ".x.y",
			Refresh: base64.RawURLEncoding.EncodeToString([]byte("nope")) + ".x.z",
		}},
		{"claims longer than a sentinel may be", Grant{Access: huge, Refresh: huge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minted, err := store.For("tpc_"+strings.ReplaceAll(tc.name, " ", "_"), "openai",
				sandbox.TokenShapeJWT, tc.grant)
			if err != nil {
				t.Fatal(err)
			}
			for _, sentinel := range []string{minted.Access, minted.Refresh} {
				if !strings.HasPrefix(sentinel, "DISTRIBUTED_OAUTH_") {
					t.Errorf("sentinel = %q; want the opaque fallback", sentinel)
				}
				if len(sentinel) > MaxSentinelBytes {
					t.Errorf("sentinel is %d bytes; the runtime refuses over %d", len(sentinel), MaxSentinelBytes)
				}
			}
			if minted.Access == minted.Refresh {
				t.Error("the pair is one value")
			}
			// The fallback has to be stable, not merely correct once. A
			// staleness check that asked a different question than the mint
			// answered would find an opaque sentinel standing in for a
			// well-formed JWT stale on every call: the file would be rewritten
			// per request, and the broker would report a pair the guest was
			// never seeded with.
			again, err := store.For("tpc_"+strings.ReplaceAll(tc.name, " ", "_"), "openai",
				sandbox.TokenShapeJWT, tc.grant)
			if err != nil {
				t.Fatal(err)
			}
			if again != minted {
				t.Errorf("the fallback re-minted on an unchanged grant: %+v then %+v", minted, again)
			}
		})
	}
}

// TestSentinelStoreHoldsNoSignatureThatVerifies: the file now carries claims
// for a JWT service, which is the shape working. What it must never carry is a
// token — so the real signature, the one segment that makes a JWT a
// credential, is nowhere in it.
func TestSentinelStoreHoldsNoSignatureThatVerifies(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSentinelStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	access := jwt(t, `{"sub":"acct_9"}`)
	if _, err := store.For("tpc_a", "openai", sandbox.TokenShapeJWT, Grant{Access: access, Refresh: access}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, SentinelFileName))
	if err != nil {
		t.Fatal(err)
	}
	signature := strings.Split(access, ".")[2]
	if signature == "" {
		t.Fatal("precondition: the fixture token must be signed")
	}
	if strings.Contains(string(body), signature) || strings.Contains(string(body), access) {
		t.Fatalf("the sentinel file holds the real token: %s", body)
	}
}

// TestSentinelStoreBoundsTheSentinelItAssemblesNotTheTokenItCopies: a provider
// that signs with very few bytes gets a *longer* forged signature than the real
// one, because the forgery is held to a floor. Measuring the real signature
// therefore passed tokens whose sentinel then came out over the bound — and the
// runtime refuses those at boot, so the mistake surfaced as a VM that would not
// start rather than as anything about a placeholder.
//
// The claims are grown a byte at a time with a deliberately short real
// signature until the mint gives up on the shape. Every JWT-shaped sentinel
// before that point has to be within the bound, and the fallback after it has
// to be about length alone — the token is still a well-formed JWT — and has to
// be stable.
func TestSentinelStoreBoundsTheSentinelItAssemblesNotTheTokenItCopies(t *testing.T) {
	// Four base64url characters: three real signature bytes, well under the
	// floor the forgery is held to.
	const shortSignature = "c2ln"
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	token := func(pad int) string {
		payload := base64.RawURLEncoding.EncodeToString(
			[]byte(`{"x":"` + strings.Repeat("y", pad) + `"}`),
		)
		return header + "." + payload + "." + shortSignature
	}
	// A store of its own per probe, so the answer is only ever a first mint.
	mint := func(t *testing.T, pad int) (string, string) {
		t.Helper()
		store, err := NewSentinelStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		access := token(pad)
		minted, err := store.For("tpc_bound", "openai", sandbox.TokenShapeJWT,
			Grant{Access: access, Refresh: access})
		if err != nil {
			t.Fatal(err)
		}
		return minted.Access, access
	}
	opaque := func(sentinel string) bool {
		return strings.HasPrefix(sentinel, "DISTRIBUTED_OAUTH_")
	}

	// Bisect to the exact claim length where the mint gives up on the shape.
	low, high := 1, MaxSentinelBytes
	if sentinel, _ := mint(t, low); opaque(sentinel) {
		t.Fatal("precondition: a short JWT must be mirrored, not fallen back on")
	}
	if sentinel, _ := mint(t, high); !opaque(sentinel) {
		t.Fatal("precondition: a token this long must be past the bound")
	}
	for low+1 < high {
		middle := (low + high) / 2
		if sentinel, _ := mint(t, middle); opaque(sentinel) {
			high = middle
		} else {
			low = middle
		}
	}

	// The longest one still mirrored: a JWT sentinel, and within the bound. The
	// bug measured the real signature, so this was minted over the bound and
	// the runtime refused the boot.
	widest, _ := mint(t, low)
	if opaque(widest) {
		t.Fatalf("pad %d fell back after the bisection said it would not", low)
	}
	if len(widest) > MaxSentinelBytes {
		t.Errorf("the widest mirrored sentinel is %d bytes; the runtime refuses over %d",
			len(widest), MaxSentinelBytes)
	}

	// One byte further: opaque, and for length alone — the token is still a
	// well-formed JWT, and one that is itself within the bound, which is
	// exactly the case a bound on the token rather than the sentinel missed.
	narrowest, tooLong := mint(t, high)
	if !opaque(narrowest) {
		t.Fatalf("pad %d was mirrored after the bisection said it would not", high)
	}
	if _, _, why := jwtClaims(tooLong); why == "" {
		t.Fatal("precondition: jwtClaims must be the thing refusing this token")
	}
	if len(tooLong) > MaxSentinelBytes {
		t.Fatalf("precondition: the refused token is itself %d bytes; the point is a token that fits and a sentinel that would not",
			len(tooLong))
	}

	// And the fallback is stable: a staleness check asking a different question
	// would re-mint this on every broker answer.
	store, err := NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	grant := Grant{Access: tooLong, Refresh: tooLong}
	first, err := store.For("tpc_bound", "openai", sandbox.TokenShapeJWT, grant)
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.For("tpc_bound", "openai", sandbox.TokenShapeJWT, grant)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Errorf("the over-long token's fallback re-minted: %+v then %+v", first, again)
	}
}
