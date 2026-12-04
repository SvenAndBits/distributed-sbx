package doctor

import (
	"fmt"
	"io/fs"
	"os/user"
	"slices"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// nodeUser is the account the node runs as in this scope: the package's own
// user for the system unit, the operator otherwise.
func (m Machine) nodeUser(scope setup.Scope) (string, error) {
	if scope == setup.System {
		return SystemDaemonUser, nil
	}

	return m.operator()
}

// writeSearch is the permission a check asks for, in the "other" position.
const writeSearch fs.FileMode = 0o3

// userMay is whether a named user is granted want on a file with this owner,
// group and mode.
func userMay(name string, uid, gid uint32, perm, want fs.FileMode) (bool, error) {
	account, err := user.Lookup(name)
	if err != nil {
		return false, fmt.Errorf("look up %s: %w", name, err)
	}
	groups, err := account.GroupIds()
	if err != nil {
		return false, fmt.Errorf("list the groups of %s: %w", name, err)
	}

	return mayAccess(account.Uid, groups, uid, gid, perm, want), nil
}

// mayAccess is the kernel's decision for a user with this uid and these group
// ids: root always, the owner's bits for the owner, the group's for a member,
// everyone's otherwise.
func mayAccess(userUID string, groups []string, uid, gid uint32, perm, want fs.FileMode) bool {
	switch {
	case userUID == "0":
		return true
	case userUID == strconv.FormatUint(uint64(uid), 10):
		return (perm>>6)&want == want
	case slices.Contains(groups, strconv.FormatUint(uint64(gid), 10)):
		return (perm>>3)&want == want
	default:
		return perm&want == want
	}
}
