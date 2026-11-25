package doctor

import (
	"io/fs"
	"testing"
)

// The permission decision apart from the account database: the owner's bits
// for the owner, the group's for a member, everyone's otherwise, and root
// whatever the mode.
func TestMayAccessByOwnerGroupOrOther(t *testing.T) {
	const owner, group = 1000, 1001

	for _, tc := range []struct {
		name   string
		uid    string
		groups []string
		perm   fs.FileMode
		want   bool
	}{
		{"owner with write and search", "1000", nil, 0o300, true},
		{"owner judged by the owner's bits alone", "1000", []string{"1001"}, 0o033, false},
		{"group member with write and search", "1002", []string{"1001"}, 0o030, true},
		{"group member judged by the group's bits alone", "1002", []string{"1001"}, 0o303, false},
		{"other with write and search", "1002", []string{"1003"}, 0o003, true},
		{"other outside a group-only directory", "1002", []string{"1003"}, 0o330, false},
		{"root whatever the mode", "0", nil, 0o000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mayAccess(tc.uid, tc.groups, owner, group, tc.perm, writeSearch); got != tc.want {
				t.Errorf("mayAccess(%s, %v, %04o, wx) = %v, want %v", tc.uid, tc.groups, tc.perm, got, tc.want)
			}
		})
	}
}

// The data directory's decision: creating an entry takes write and search on
// the directory, and either alone is not enough.
func TestMayWriteAndSearch(t *testing.T) {
	const owner, group = 1000, 1001

	for _, tc := range []struct {
		name string
		uid  string
		perm fs.FileMode
		want bool
	}{
		{"owner with write and search", "1000", 0o700, true},
		{"owner with search only", "1000", 0o500, false},
		{"owner with write only", "1000", 0o200, false},
		{"other on a world-writable directory", "1002", 0o777, true},
		{"other on an owner-only directory", "1002", 0o755, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mayAccess(tc.uid, nil, owner, group, tc.perm, writeSearch); got != tc.want {
				t.Errorf("mayAccess(%s, %04o, wx) = %v, want %v", tc.uid, tc.perm, got, tc.want)
			}
		})
	}
}
