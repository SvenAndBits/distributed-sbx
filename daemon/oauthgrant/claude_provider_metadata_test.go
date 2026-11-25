//go:build (darwin || linux) && claude_native_refresh_proof

package oauthgrant

import (
	"bytes"
	"strings"
	"testing"
)

const providerACLTestRow = `<dict>
<key>authorizations</key><array><string>decrypt</string><string>encrypt</string></array>
<key>description</key><string>alpha</string>
<key>description-present</key><true/>
<key>applications</key><array><data>YQ==</data><data>Yg==</data></array>
<key>any-application</key><false/>
<key>prompt-version</key><integer>0</integer>
<key>prompt-flags</key><integer>1</integer>
</dict>`

func TestProviderACLSemanticCanonicalization(t *testing.T) {
	wrap := func(rows string) []byte { return []byte(`<plist version="1.0"><array>` + rows + `</array></plist>`) }
	reordered := `<dict>
<key>prompt-flags</key><integer>01</integer>
<key>any-application</key><false/>
<key>applications</key><array><data> Yg==
</data><data>YQ==</data></array>
<key>description-present</key><true/>
<key>description</key><string>alpha</string>
<key>prompt-version</key><integer>0</integer>
<key>authorizations</key><array><string>encrypt</string><string>decrypt</string></array>
</dict>`
	second := strings.ReplaceAll(providerACLTestRow, "alpha", "beta")
	a, err := canonicalProviderACL(wrap(providerACLTestRow + second))
	if err != nil {
		t.Fatal(err)
	}
	b, err := canonicalProviderACL(wrap(second + reordered))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("semantic ACL changed with plist/dictionary/set ordering or encoding whitespace")
	}
}

func TestProviderACLCanonicalizationPreservesEveryField(t *testing.T) {
	wrap := func(row string) []byte { return []byte(`<plist><array>` + row + `</array></plist>`) }
	before, err := canonicalProviderACL(wrap(providerACLTestRow))
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, from, to string }{
		{"authorizations", "decrypt", "sign"},
		{"description", "alpha", "alpha "},
		{"description-presence", "<key>description-present</key><true/>", "<key>description-present</key><false/>"},
		{"trusted-code-identity", "YQ==", "Yw=="},
		{"any-application", "<key>any-application</key><false/>", "<key>any-application</key><true/>"},
		{"prompt-version", "<integer>0</integer>", "<integer>2</integer>"},
		{"prompt-flags", "<integer>1</integer>", "<integer>2</integer>"},
	} {
		t.Run(change.name, func(t *testing.T) {
			after, err := canonicalProviderACL(wrap(strings.ReplaceAll(providerACLTestRow, change.from, change.to)))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(before, after) {
				t.Fatal("canonical ACL discarded a meaningful changed field")
			}
		})
	}
}

func TestProviderACLChangedFieldsDoesNotExposeValues(t *testing.T) {
	before := []byte(`<plist><array>` + providerACLTestRow + `</array></plist>`)
	after := []byte(strings.ReplaceAll(string(before), "alpha", "private-metadata-description"))
	changed := providerACLChangedFields(before, after)
	if len(changed) != 1 || changed[0] != "decrypt,encrypt:description" {
		t.Fatal("ACL diagnostic must identify the authorization and changed field without including metadata values")
	}
}

func TestProviderACLPartitionDictionaryPreservesMembership(t *testing.T) {
	wrap := func(members string) []byte {
		row := strings.ReplaceAll(providerACLTestRow, "<string>decrypt</string><string>encrypt</string>", "<string>ACLAuthorizationPartitionID</string>")
		row = strings.ReplaceAll(row, "<string>alpha</string>", `<dict><key>Partitions</key><array>`+members+`</array></dict>`)
		return []byte(`<plist><array>` + row + `</array></plist>`)
	}
	first := `<string>fixture-a</string><string>fixture-b</string>`
	reordered := `<string>fixture-b</string><string>fixture-a</string>`
	before, err := canonicalProviderACL(wrap(first))
	if err != nil {
		t.Fatal(err)
	}
	after, err := canonicalProviderACL(wrap(reordered))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("partition membership ordering changed semantic policy")
	}
	for _, changed := range []string{`<string>fixture-a</string><string>fixture-c</string>`, first + `<string>fixture-a</string>`} {
		policy, err := canonicalProviderACL(wrap(changed))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(before, policy) {
			t.Fatal("partition membership or multiplicity change was discarded")
		}
		fields := providerACLChangedFields(wrap(first), wrap(changed))
		if len(fields) != 1 || fields[0] != "ACLAuthorizationPartitionID:description" {
			t.Fatal("partition policy change was not identified without exposing memberships")
		}
	}
}
