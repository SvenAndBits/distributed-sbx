//go:build (darwin || linux) && claude_native_refresh_proof

package oauthgrant

import (
	"bytes"
	"strings"
	"testing"
)

const providerPartitionPolicyTestRow = `<dict>
<key>authorizations</key><array><string>ACLAuthorizationPartitionID</string></array>
<key>description</key><dict><key>Partitions</key><array><string>fixture-a</string><string>fixture-b</string></array></dict>
<key>description-present</key><true/>
<key>applications</key><array/>
<key>any-application</key><true/>
<key>prompt-version</key><integer>0</integer>
<key>prompt-flags</key><integer>0</integer>
</dict>`

func providerAccessPolicyTestDocument() string {
	integrity := strings.ReplaceAll(providerACLTestRow, "<string>decrypt</string><string>encrypt</string>", "<string>ACLAuthorizationIntegrity</string>")
	integrity = strings.ReplaceAll(integrity, "alpha", "integrity-hash")
	return `<plist><array>` + providerACLTestRow + providerPartitionPolicyTestRow + integrity + `</array></plist>`
}

func TestProviderAccessPolicyAllowsOnlyManagedMembershipValues(t *testing.T) {
	before := []byte(providerAccessPolicyTestDocument())
	a, original, err := providerAccessPolicy(before)
	if err != nil {
		t.Fatal(err)
	}
	if len(original) != 2 {
		t.Fatal("full partition memberships were not retained in memory")
	}
	after := []byte(strings.ReplaceAll(string(before), "<string>fixture-b</string>", "<string>fixture-c</string><string>fixture-c</string>"))
	b, updated, err := providerAccessPolicy(after)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("OS-managed membership values changed the access-policy projection")
	}
	if len(updated) != 3 || updated[1] != "fixture-c" || updated[2] != "fixture-c" {
		t.Fatal("partition diagnostics discarded membership values or multiplicity")
	}
	fullBefore, err := canonicalProviderACL(before)
	if err != nil {
		t.Fatal(err)
	}
	fullAfter, err := canonicalProviderACL(after)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(fullBefore, fullAfter) {
		t.Fatal("full metadata comparison discarded changed partition values")
	}
	if !strings.Contains(string(before), "<string>fixture-b</string>") {
		t.Fatal("policy projection mutated the full metadata input")
	}
}

func TestProviderAccessPolicyRetainsOtherControls(t *testing.T) {
	document := providerAccessPolicyTestDocument()
	baseline, _, err := providerAccessPolicy([]byte(document))
	if err != nil {
		t.Fatal(err)
	}
	partitionChanges := []struct{ name, from, to string }{
		{"prompt-flags", "<key>prompt-flags</key><integer>0</integer>", "<key>prompt-flags</key><integer>1</integer>"},
		{"prompt-version", "<key>prompt-version</key><integer>0</integer>", "<key>prompt-version</key><integer>1</integer>"},
		{"trusted-applications", "<key>applications</key><array/>", "<key>applications</key><array><data>YQ==</data></array>"},
		{"any-application", "<key>any-application</key><true/>", "<key>any-application</key><false/>"},
		{"description-presence", "<key>description-present</key><true/>", "<key>description-present</key><false/>"},
		{"authorization-tag", "<string>ACLAuthorizationPartitionID</string>", "<string>OtherAuthorization</string>"},
		{"mixed-authorizations", "<string>ACLAuthorizationPartitionID</string>", "<string>ACLAuthorizationPartitionID</string><string>OtherAuthorization</string>"},
	}
	tests := []struct{ name, input string }{
		{"partition-row-removed", strings.ReplaceAll(document, providerPartitionPolicyTestRow, "")},
		{"partition-row-duplicated", strings.ReplaceAll(document, providerPartitionPolicyTestRow, providerPartitionPolicyTestRow+providerPartitionPolicyTestRow)},
		{"ordinary-description", strings.ReplaceAll(document, "alpha", "changed")},
		{"integrity-description", strings.ReplaceAll(document, "integrity-hash", "changed-integrity-hash")},
		{"ordinary-authorization", strings.ReplaceAll(document, "decrypt", "sign")},
	}
	for _, change := range partitionChanges {
		row := strings.ReplaceAll(providerPartitionPolicyTestRow, change.from, change.to)
		tests = append(tests, struct{ name, input string }{change.name, strings.ReplaceAll(document, providerPartitionPolicyTestRow, row)})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			policy, _, err := providerAccessPolicy([]byte(test.input))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(policy, baseline) {
				t.Fatal("access-policy projection discarded a non-membership change")
			}
		})
	}
}

func TestProviderAccessPolicyRejectsUnknownPartitionFields(t *testing.T) {
	for _, description := range []string{
		`<dict><key>Partitions</key><array/><key>UnknownPolicy</key><true/></dict>`,
		`<dict><key>Partitions</key><string>not-an-array</string></dict>`,
		`<dict><key>Partitions</key><array><integer>1</integer></array></dict>`,
		`<string>opaque-hex-is-not-a-decoded-policy</string>`,
	} {
		row := strings.ReplaceAll(providerPartitionPolicyTestRow, `<dict><key>Partitions</key><array><string>fixture-a</string><string>fixture-b</string></array></dict>`, description)
		input := strings.ReplaceAll(providerAccessPolicyTestDocument(), providerPartitionPolicyTestRow, row)
		if _, _, err := providerAccessPolicy([]byte(input)); err == nil {
			t.Fatal("unknown or malformed partition policy was silently projected out")
		}
	}
	missing := strings.ReplaceAll(providerAccessPolicyTestDocument(), `<key>description</key><dict><key>Partitions</key><array><string>fixture-a</string><string>fixture-b</string></array></dict>`, "")
	if _, _, err := providerAccessPolicy([]byte(missing)); err == nil {
		t.Fatal("missing partition description was silently projected out")
	}
}
