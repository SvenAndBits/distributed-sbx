package oauthgrant

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMintStoreHoldsSecretsAtSixHundred: the file is a credential file, unlike
// the sentinel file it sits beside, and it is written at the mode the host
// credential files are — nothing else on the machine may read a guest's API
// key.
func TestMintStoreHoldsSecretsAtSixHundred(t *testing.T) {
	dir := t.TempDir()
	store, err := NewMintStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Mint("tpc_1", "claude", "sk-ant-the-real-key", nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, MintedFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("minted file mode = %o; want 600", info.Mode().Perm())
	}
}

// TestMintStoreNamesASentinelThatIsNotTheSecret is the whole promise at store
// level: what comes back stands for the value and shares no bytes with it, with
// anything the caller reserved, or with a sentinel already standing for
// something else on this topic.
func TestMintStoreNamesASentinelThatIsNotTheSecret(t *testing.T) {
	store, err := NewMintStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reserved := []string{"DISTRIBUTED_OAUTH_access_abc", "DISTRIBUTED_OAUTH_refresh_def"}
	first, err := store.Mint("tpc_1", "claude", "sk-ant-first", reserved)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Mint("tpc_1", "claude", "sk-ant-second", reserved)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" || first == second {
		t.Fatalf("sentinels = %q and %q; want two distinct placeholders", first, second)
	}
	for _, sentinel := range []string{first, second} {
		for _, other := range append([]string{"sk-ant-first", "sk-ant-second"}, reserved...) {
			if overlaps(sentinel, other) {
				t.Errorf("sentinel %q overlaps %q; the runtime refuses such a pair", sentinel, other)
			}
		}
	}

	held, err := store.For("tpc_1", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 2 || held[0].Sentinel != first || held[0].Value != "sk-ant-first" ||
		held[1].Sentinel != second || held[1].Value != "sk-ant-second" {
		t.Fatalf("held = %+v; want both pairs in the order they were minted", held)
	}
}

// TestMintStoreAnswersTheSameSecretWithTheSameSentinel: a harness that retries
// its key creation on a dropped connection must not burn a slot per attempt,
// and one secret with two sentinels is two things to substitute where one
// would do.
func TestMintStoreAnswersTheSameSecretWithTheSameSentinel(t *testing.T) {
	store, err := NewMintStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Mint("tpc_1", "claude", "sk-ant-the-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.Mint("tpc_1", "claude", "sk-ant-the-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Errorf("second mint of one value = %q; want the sentinel already standing for it, %q", again, first)
	}
	held, err := store.For("tpc_1", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 {
		t.Fatalf("held = %+v; want one pair, not one per attempt", held)
	}
}

// TestMintStoreRefusesTheSeventeenth: the bound is the fork runtime's, and this
// side refuses first so the grant that ran away is named here rather than
// closing a connection with an error only the runtime knows.
func TestMintStoreRefusesTheSeventeenth(t *testing.T) {
	store, err := NewMintStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range MaxMintedPerGrant {
		if _, err := store.Mint("tpc_1", "claude", fmt.Sprintf("sk-ant-%02d", i), nil); err != nil {
			t.Fatalf("mint %d of %d: %v", i+1, MaxMintedPerGrant, err)
		}
	}
	_, err = store.Mint("tpc_1", "claude", "sk-ant-one-too-many", nil)
	if !errors.Is(err, ErrMintLimit) {
		t.Fatalf("the seventeenth mint = %v; want ErrMintLimit", err)
	}
	// The bound is per grant, not per topic: a second service on the same topic
	// is a different grant with its own list.
	if _, err := store.Mint("tpc_1", "openai", "sk-oai-the-key", nil); err != nil {
		t.Fatalf("a second service on the same topic was refused: %v", err)
	}
	held, err := store.For("tpc_1", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != MaxMintedPerGrant {
		t.Fatalf("held = %d; the refused mint must not have been stored", len(held))
	}
}

// TestMintStoreRefusesASecretThatIsNotOne: a mint with nothing in it is a
// response the runtime misread or an endpoint that answered with an empty
// field, and a sentinel standing for the empty string would substitute
// everywhere.
func TestMintStoreRefusesASecretThatIsNotOne(t *testing.T) {
	store, err := NewMintStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Mint("tpc_1", "claude", "", nil); err == nil {
		t.Fatal("an empty secret was minted")
	}
}

// TestMintStoreRefusesAValueTooLargeToBeASecret: an API key is a hundred bytes.
// The node writes this file to disk and hands every value back on every load,
// so what it will hold is bounded here rather than only by a limit that lives
// in the runtime's repository and is on a whole message, not on one field.
func TestMintStoreRefusesAValueTooLargeToBeASecret(t *testing.T) {
	store, err := NewMintStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The bound itself is accepted — a refusal one byte early is a refusal
	// nobody could predict from the constant.
	if _, err := store.Mint("tpc_1", "claude", strings.Repeat("k", MaxMintedValueBytes), nil); err != nil {
		t.Fatalf("a value exactly at the bound was refused: %v", err)
	}
	_, err = store.Mint("tpc_1", "claude", strings.Repeat("k", MaxMintedValueBytes+1), nil)
	if !errors.Is(err, ErrMintTooLarge) {
		t.Fatalf("a value past the bound = %v; want ErrMintTooLarge", err)
	}
	held, err := store.For("tpc_1", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 {
		t.Fatalf("held = %d; the refused value must not have been stored", len(held))
	}
}

// TestMintStoreSurvivesARestartAndForgetsOnlyTheDeletedTopic: the store is a
// file, and the node process that reads it is not the one that wrote it — a VM
// resumed after a node restart still holds the sentinel on its disk. Deletion
// is the topic's, and it takes nothing of the topic beside it.
func TestMintStoreSurvivesARestartAndForgetsOnlyTheDeletedTopic(t *testing.T) {
	dir := t.TempDir()
	store, err := NewMintStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	mine, err := store.Mint("tpc_mine", "claude", "sk-ant-mine", nil)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := store.Mint("tpc_theirs", "claude", "sk-ant-theirs", nil)
	if err != nil {
		t.Fatal(err)
	}

	// A second store over the same directory is what the next `distributed-node
	// serve` builds.
	restarted, err := NewMintStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	held, err := restarted.For("tpc_mine", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].Sentinel != mine || held[0].Value != "sk-ant-mine" {
		t.Fatalf("after a restart, held = %+v; want the pair minted before it", held)
	}

	if err := restarted.Delete("tpc_mine"); err != nil {
		t.Fatal(err)
	}
	if held, err = restarted.For("tpc_mine", "claude"); err != nil || len(held) != 0 {
		t.Fatalf("after deleting the topic, held = %+v (%v); want nothing", held, err)
	}
	if held, err = restarted.For("tpc_theirs", "claude"); err != nil ||
		len(held) != 1 || held[0].Sentinel != theirs {
		t.Fatalf("the other topic's secret = %+v (%v); want it untouched", held, err)
	}
	// Deleting a topic that holds nothing is what a node does for every
	// topic that never minted a secret.
	if err := restarted.Delete("tpc_never_minted"); err != nil {
		t.Fatalf("deleting a topic with nothing minted: %v", err)
	}
}

// TestMintStoreFailsLoudlyOnAMalformedFile: a file that is there and cannot be
// read is not an empty store. Answering "nothing minted" would send the guest's
// sentinel upstream verbatim.
func TestMintStoreFailsLoudlyOnAMalformedFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, MintedFileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewMintStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.For("tpc_1", "claude"); err == nil {
		t.Fatal("a malformed minted file read as an empty store")
	}
	_, err = store.Mint("tpc_1", "claude", "sk-ant-the-key", nil)
	if err == nil {
		t.Fatal("a malformed minted file was overwritten by a mint")
	}
	if strings.Contains(err.Error(), "sk-ant-the-key") {
		t.Errorf("the failure names the secret: %v", err)
	}
}
