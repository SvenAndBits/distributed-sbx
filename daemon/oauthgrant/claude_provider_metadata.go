//go:build (darwin || linux) && claude_native_refresh_proof

package oauthgrant

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"sort"
	"strconv"
	"strings"
)

type providerMetadata struct {
	identity     [sha256.Size]byte
	policy       [sha256.Size]byte // Full metadata, including OS-managed memberships.
	accessPolicy [sha256.Size]byte
	partitions   []string
	acl          []byte // Public metadata only, retained in memory for safe field-name diffs.
}

// The operator permits macOS to regenerate only partition membership values.
// Keep the complete row and every other field in the comparison. Raw metadata
// and the full canonical fingerprint remain unchanged for data diagnostics.
func providerAccessPolicy(data []byte) ([]byte, []string, error) {
	var root providerACLNode
	if xml.Unmarshal(data, &root) != nil || root.XMLName.Local != "plist" || len(root.Children) != 1 || root.Children[0].XMLName.Local != "array" {
		return nil, nil, errors.New("could not decode native ACL policy")
	}
	var members []string
	for rowIndex := range root.Children[0].Children {
		row := &root.Children[0].Children[rowIndex]
		if row.XMLName.Local != "dict" || len(row.Children)%2 != 0 {
			return nil, nil, errors.New("invalid native ACL policy row")
		}
		partition := false
		description := -1
		for index := 0; index < len(row.Children); index += 2 {
			field, value := row.Children[index], row.Children[index+1]
			if field.Text == "authorizations" {
				partition = value.XMLName.Local == "array" && len(value.Children) == 1 && value.Children[0].XMLName.Local == "string" && value.Children[0].Text == "ACLAuthorizationPartitionID"
			}
			if field.Text == "description" {
				description = index + 1
			}
		}
		if !partition {
			continue
		}
		// Fail rather than discard unknown policy fields or normalize a row
		// merely because its description resembles a partition payload.
		if description < 0 {
			return nil, nil, errors.New("partition ACL description is missing")
		}
		value := &row.Children[description]
		if value.XMLName.Local != "dict" || len(value.Children) != 2 || value.Children[0].XMLName.Local != "key" || value.Children[0].Text != "Partitions" || value.Children[1].XMLName.Local != "array" {
			return nil, nil, errors.New("unsupported native partition policy fields")
		}
		for _, member := range value.Children[1].Children {
			if member.XMLName.Local != "string" || len(member.Children) != 0 {
				return nil, nil, errors.New("invalid native partition membership")
			}
			members = append(members, member.Text)
		}
		value.Children[1].Children = nil // Only these OS-managed values are projected out.
	}
	canonical, err := canonicalProviderACLNode(root.Children[0])
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(members) // Preserve duplicates and counts for diagnostics.
	return []byte(canonical), members, nil
}

// Reports authorization names and changed field names, never descriptions,
// application paths, code requirements or raw snapshot contents. The overall
// policy digest still includes full rows and their field associations.
func providerACLChangedFields(before, after []byte) []string {
	a, errA := providerACLDetails(before)
	b, errB := providerACLDetails(after)
	if errA != nil || errB != nil {
		return []string{"metadata-details-unavailable"}
	}
	keys := make(map[string]bool)
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	var changed []string
	for key := range keys {
		if a[key] != b[key] {
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	if len(changed) == 0 {
		return []string{"ACL-row-associations-or-multiplicity"}
	}
	return changed
}

func providerACLDetails(data []byte) (map[string][sha256.Size]byte, error) {
	var root providerACLNode
	if xml.Unmarshal(data, &root) != nil || len(root.Children) != 1 {
		return nil, errors.New("invalid ACL details")
	}
	values := make(map[string][]string)
	for _, row := range root.Children[0].Children {
		if row.XMLName.Local != "dict" || len(row.Children)%2 != 0 {
			return nil, errors.New("invalid ACL detail row")
		}
		var authorizations []string
		for index := 0; index < len(row.Children); index += 2 {
			if row.Children[index].Text == "authorizations" {
				for _, authorization := range row.Children[index+1].Children {
					if authorization.XMLName.Local != "string" {
						return nil, errors.New("invalid ACL authorization detail")
					}
					authorizations = append(authorizations, authorization.Text)
				}
			}
		}
		sort.Strings(authorizations)
		for index := 0; index < len(row.Children); index += 2 {
			key := strings.Join(authorizations, ",") + ":" + row.Children[index].Text
			value, err := canonicalProviderACLNode(row.Children[index+1])
			if err != nil {
				return nil, err
			}
			values[key] = append(values[key], value)
		}
	}
	result := make(map[string][sha256.Size]byte)
	for key, entries := range values {
		sort.Strings(entries)
		encoded, err := json.Marshal(entries)
		if err != nil {
			return nil, errors.New("could not encode ACL details")
		}
		result[key] = sha256.Sum256(encoded)
	}
	return result, nil
}

type providerACLNode struct {
	XMLName  xml.Name
	Text     string            `xml:",chardata"`
	Children []providerACLNode `xml:",any"`
}

type providerACLValue struct {
	Kind     string
	Value    string
	Children []string
}

func canonicalProviderACL(data []byte) ([]byte, error) {
	var root providerACLNode
	if xml.Unmarshal(data, &root) != nil || root.XMLName.Local != "plist" || len(root.Children) != 1 || root.Children[0].XMLName.Local != "array" {
		return nil, errors.New("could not decode native ACL metadata")
	}
	value, err := canonicalProviderACLNode(root.Children[0])
	if err != nil {
		return nil, err
	}
	return []byte(value), nil
}

func canonicalProviderACLNode(node providerACLNode) (string, error) {
	value := providerACLValue{Kind: node.XMLName.Local}
	switch value.Kind {
	case "array":
		// In this owned snapshot schema all arrays are sets: ACL rows,
		// authorization actions, and trusted applications. Preserve duplicates.
		for _, child := range node.Children {
			canonical, err := canonicalProviderACLNode(child)
			if err != nil {
				return "", err
			}
			value.Children = append(value.Children, canonical)
		}
		sort.Strings(value.Children)
	case "dict":
		if len(node.Children)%2 != 0 {
			return "", errors.New("invalid native ACL metadata dictionary")
		}
		for index := 0; index < len(node.Children); index += 2 {
			key := node.Children[index]
			if key.XMLName.Local != "key" {
				return "", errors.New("invalid native ACL metadata key")
			}
			child, err := canonicalProviderACLNode(node.Children[index+1])
			if err != nil {
				return "", err
			}
			entry, err := json.Marshal(providerACLValue{Kind: "entry", Value: key.Text, Children: []string{child}})
			if err != nil {
				return "", errors.New("could not encode native ACL metadata entry")
			}
			value.Children = append(value.Children, string(entry))
		}
		sort.Strings(value.Children)
	case "string":
		value.Value = node.Text // Description whitespace is meaningful.
	case "data":
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(node.Text), ""))
		if err != nil {
			return "", errors.New("invalid trusted application metadata")
		}
		value.Value = base64.StdEncoding.EncodeToString(decoded)
	case "integer":
		number, err := strconv.ParseUint(strings.TrimSpace(node.Text), 10, 64)
		if err != nil {
			return "", errors.New("invalid native ACL prompt metadata")
		}
		value.Value = strconv.FormatUint(number, 10)
	case "true", "false":
	default:
		return "", errors.New("unsupported native ACL metadata type")
	}
	if value.Kind != "array" && value.Kind != "dict" && len(node.Children) != 0 {
		return "", errors.New("unexpected nested native ACL metadata")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", errors.New("could not encode canonical native ACL metadata")
	}
	return string(encoded), nil
}
