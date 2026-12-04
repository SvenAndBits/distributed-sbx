//go:build darwin && cgo && claude_native_refresh_proof

package oauthgrant

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
)

// Uses only one newly created temporary Keychain. No login Keychain, CLI,
// provider, prompting, search-list mutation or live profile is involved.
func providerNativeMetadataFixture(t *testing.T) (string, claudecredentials.Profile) {
	t.Helper()
	root := t.TempDir()
	// Match existing partitioned native fixtures: this path component selects
	// format 0x200 without entering or changing the user's actual home stores.
	directory := filepath.Join(root, "Library", "Keychains")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "metadata.keychain-db")
	if err := grantKeychainFixture(path, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := grantKeychainFixture(path, false); err != nil {
			t.Fatal(err)
		}
	})
	version, err := providerMetadataFixtureVersion(path)
	if err != nil || version != 0x200 {
		t.Fatalf("owned temporary Keychain must use partitioned format 0x200: format=%#x error=%v", version, err)
	}
	profile := claudecredentials.Profile{Directory: root, Service: "distributed-owned-proof-metadata", Account: "synthetic"}
	payload := []byte(`{"claudeAiOauth":{"accessToken":"synthetic-access","refreshToken":"synthetic-refresh","expiresAt":1,"proofGrantSibling":{"preserved":true}},"proofSibling":{"preserved":true}}`)
	if err := grantKeychainWriteFixture(path, profile, payload); err != nil {
		t.Fatal(err)
	}
	return path, profile
}

func TestProviderNativeMetadataStableAcrossReadAndUpdate(t *testing.T) {
	path, profile := providerNativeMetadataFixture(t)
	baseline, err := readProviderMetadataAt(path, profile)
	if err != nil {
		t.Fatal(err)
	}
	check := func(stage string) {
		t.Helper()
		current, err := readProviderMetadataAt(path, profile)
		if err != nil {
			t.Fatal(err)
		}
		if current.identity != baseline.identity {
			t.Fatal("temporary native persistent identity changed:", stage)
		}
		if current.accessPolicy != baseline.accessPolicy {
			t.Fatal("temporary native access controls changed:", stage, "; changed ACL fields:", providerACLChangedFields(baseline.acl, current.acl))
		}
	}
	k := claudecredentials.NewKeychain(path)
	const observations = 8
	for index := range observations {
		check("repeat snapshot before read")
		item, err := k.ReadNative(profile)
		if err != nil {
			t.Fatal(err)
		}
		check("after ReadNative")
		if err := k.UpdateOAuth(item, map[string]json.RawMessage{"expiresAt": json.RawMessage(strconv.Itoa(index + 2))}); err != nil {
			t.Fatal(err)
		}
		check("after definitive UpdateOAuth")
		updated, err := k.ReadNative(profile)
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			OAuth struct {
				Expires int `json:"expiresAt"`
			} `json:"claudeAiOauth"`
			Sibling struct {
				Preserved bool `json:"preserved"`
			} `json:"proofSibling"`
		}
		if json.Unmarshal(updated.Payload(), &document) != nil || document.OAuth.Expires != index+2 || !document.Sibling.Preserved {
			t.Fatal("temporary native update did not persist expiry while preserving the sibling")
		}
		check("after verification ReadNative")
	}
}

// Unlike the same-creator baseline, this fixture retains the writer's original
// membership AND adds a distinct synthetic membership. macOS may regenerate
// these memberships; ordinary access controls, identity and grant fields remain
// checked. The subject is the unchanged production native data-only writer.
func TestProviderNativePartitionUpdateKeepsAccessControls(t *testing.T) {
	path, profile := providerNativeMetadataFixture(t)
	initial, err := readProviderMetadataAt(path, profile)
	if err != nil {
		t.Fatal(err)
	}
	originalMembers := initial.partitions
	if len(originalMembers) == 0 {
		t.Fatal("owned modern fixture must initially have partition membership")
	}
	if err := extendProviderOwnedPartitionFixture(path, profile); err != nil {
		t.Fatal(err)
	}
	before, err := readProviderMetadataAt(path, profile)
	if err != nil {
		t.Fatal(err)
	}
	beforeMembers := before.partitions
	if before.identity != initial.identity || len(beforeMembers) != len(originalMembers)+1 || !slices.Contains(beforeMembers, "teamid:distributed-proof-synthetic") {
		t.Fatal("owned fixture did not establish an additional distinct partition membership while preserving identity")
	}
	for _, member := range originalMembers {
		if !slices.Contains(beforeMembers, member) {
			t.Fatal("owned fixture setup lost an original membership")
		}
	}
	k := claudecredentials.NewKeychain(path)
	item, err := k.ReadNative(profile)
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]json.RawMessage{
		"accessToken":  json.RawMessage(`"synthetic-access-updated"`),
		"refreshToken": json.RawMessage(`"synthetic-refresh-updated"`),
		"expiresAt":    json.RawMessage("0"),
	}
	if err := k.UpdateOAuth(item, changes); err != nil {
		t.Fatal(err)
	}
	after, err := readProviderMetadataAt(path, profile)
	if err != nil {
		t.Fatal(err)
	}
	afterMembers := after.partitions
	membershipChanged := !slices.Equal(beforeMembers, afterMembers)
	t.Logf("owned native update: identity-preserved=%t partition-membership-changed=%t before-count=%d after-count=%d", before.identity == after.identity, membershipChanged, len(beforeMembers), len(afterMembers))
	if before.identity != after.identity {
		t.Fatal("native UpdateOAuth changed owned item persistent identity")
	}
	if membershipChanged && before.policy == after.policy {
		t.Fatal("full native metadata fingerprint discarded changed partition memberships")
	}
	if before.accessPolicy != after.accessPolicy {
		t.Fatal("native UpdateOAuth changed other owned ACL policy fields:", providerACLChangedFields(before.acl, after.acl))
	}
	updated, err := k.ReadNative(profile)
	if err != nil {
		t.Fatal(err)
	}
	grant := providerTokens(t, updated.Payload())
	if grant.Access != "synthetic-access-updated" || grant.Refresh != "synthetic-refresh-updated" {
		t.Fatal("owned native update did not persist the new synthetic grant")
	}
	checkProviderPreserved(t, item.Payload(), updated.Payload(), false)
	checkProviderPreserved(t, item.Payload(), updated.Payload(), true)
	var document struct {
		OAuth struct {
			Expires int `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(updated.Payload(), &document) != nil || document.OAuth.Expires != 0 {
		t.Fatal("owned native expiry update was not persisted")
	}
}

func TestProviderNativePartitionEncodingPreservesSemantics(t *testing.T) {
	first := `<plist version="1.0"><dict><key>Partitions</key><array><string>fixture-a</string><string>fixture-b</string></array></dict></plist>`
	reordered := `<plist version="1.0"><dict><key>Partitions</key><array><string>fixture-b</string><string>fixture-a</string></array></dict></plist>`
	canonical := func(input string, binary bool) string {
		t.Helper()
		encoded, err := providerPartitionEncodingFixture(input, binary)
		if err != nil {
			t.Fatal(err)
		}
		var root providerACLNode
		if xml.Unmarshal(encoded, &root) != nil || len(root.Children) != 1 {
			t.Fatal("invalid synthetic partition codec result")
		}
		value, err := canonicalProviderACLNode(root.Children[0])
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	baseline := canonical(first, false)
	if canonical(first, true) != baseline || canonical(reordered, true) != baseline || canonical(reordered, false) != baseline {
		t.Fatal("XML/binary encoding or membership ordering changed semantic partition policy")
	}
	different := `<plist version="1.0"><dict><key>Partitions</key><array><string>fixture-a</string><string>fixture-c</string></array></dict></plist>`
	duplicate := `<plist version="1.0"><dict><key>Partitions</key><array><string>fixture-a</string><string>fixture-a</string><string>fixture-b</string></array></dict></plist>`
	if canonical(different, true) == baseline || canonical(duplicate, false) == baseline {
		t.Fatal("partition canonicalization discarded a changed membership or multiplicity")
	}
	unknown := `<plist version="1.0"><dict><key>Partitions</key><array/><key>UnknownPolicy</key><true/></dict></plist>`
	if _, err := providerPartitionEncodingFixture(unknown, false); err == nil {
		t.Fatal("partition decoder silently accepted unknown policy fields")
	}
}
