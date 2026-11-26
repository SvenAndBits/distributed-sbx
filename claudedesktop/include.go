package claudedesktop

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// The marked Include block at the top of ~/.ssh/config (ADR 0061). OpenSSH
// applies an Include outside any Host block to every host, so the block goes
// before the first Host line.
const (
	includeBegin = "# BEGIN distributed-claude-desktop: added by login, removed by logout"
	includeEnd   = "# END distributed-claude-desktop"
)

// created records what login created below ~/.ssh, so that logout removes
// exactly that.
type created struct {
	SSHDir    bool `json:"sshDir"`
	SSHConfig bool `json:"sshConfig"`
}

// includeBlock is the block's lines for the helper's ssh_config.
func includeBlock(paths Paths) (string, error) {
	target, err := configPath(paths.SSHConfig())
	if err != nil {
		return "", err
	}
	return includeBegin + "\nInclude " + target + "\n" + includeEnd + "\n", nil
}

// configPath quotes an absolute path for an OpenSSH configuration line.
// Caller validation: OpenSSH expands % and ~ tokens and has no escape for a
// double quote, so a path with them would name another file.
func configPath(path string) (string, error) {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\"%~'\\") || strings.ContainsFunc(path, isControl) {
		return "", fmt.Errorf("%s cannot be written into an OpenSSH configuration: it must be absolute and contain no quotes, backslashes, %% or ~", path)
	}
	return strconv.Quote(path), nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// resolveLink follows a symbolic link, so that an atomic write replaces the
// file a dotfile manager links to rather than the link.
func resolveLink(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil // a missing file is written where it is named
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("follow the link %s: %w", path, err)
	}
	return resolved, nil
}

// addInclude puts the block at the top of ~/.ssh/config, creating ~/.ssh
// (0700) and the file (0600) when absent and keeping every other byte and the
// file's mode. A block already present is updated in place.
func addInclude(paths Paths) error {
	block, err := includeBlock(paths)
	if err != nil {
		return err
	}
	var record created
	if err := readJSON(paths.Created(), &record); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := os.Stat(paths.UserSSHDir()); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(paths.UserSSHDir(), 0o700); err != nil {
			return fmt.Errorf("create %s: %w", paths.UserSSHDir(), err)
		}
		record.SSHDir = true
	} else if err != nil {
		return fmt.Errorf("read %s: %w", paths.UserSSHDir(), err)
	}
	target, err := resolveLink(paths.UserSSHConfig())
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	data, err := os.ReadFile(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		record.SSHConfig = true
	case err != nil:
		return fmt.Errorf("read %s: %w", target, err)
	default:
		info, err := os.Stat(target)
		if err != nil {
			return fmt.Errorf("read %s: %w", target, err)
		}
		mode = info.Mode().Perm()
	}
	// Recorded before the file is written: a logout after a failed write
	// still knows the file was not the operator's.
	if err := writeJSON(paths.Created(), record); err != nil {
		return err
	}
	content := string(data)
	// The block takes the file's line ending, so a CRLF file stays CRLF and
	// logout restores it exactly.
	nl := lineEnding(data)
	block = strings.ReplaceAll(block, "\n", nl)
	var updated string
	if start, end, found := findBlock(content); found {
		updated = content[:start] + block + content[end:]
	} else if content == "" {
		updated = block
	} else {
		// One blank line between the block and the operator's first line,
		// removed again with the block.
		updated = block + nl + content
	}
	if updated == content {
		return nil
	}
	return writeAtomic(target, []byte(updated), mode)
}

// findBlock locates the block's lines in content: the start of its first line
// and the end of its last, line ending (LF or CRLF) included.
func findBlock(content string) (int, int, bool) {
	start := lineIndex(content, includeBegin)
	if start < 0 {
		return 0, 0, false
	}
	rest := lineIndex(content[start:], includeEnd)
	if rest < 0 {
		return 0, 0, false
	}
	end := start + rest + len(includeEnd)
	end += lineBreak(content[end:])
	return start, end, true
}

// lineBreak is the length of the line ending that content starts with: 2
// for CRLF, 1 for LF, else 0.
func lineBreak(content string) int {
	switch {
	case strings.HasPrefix(content, "\r\n"):
		return len("\r\n")
	case strings.HasPrefix(content, "\n"):
		return len("\n")
	}
	return 0
}

// lineIndex is the offset of the first line of content that equals line,
// ending in LF or CRLF; an editor may have converted the file to CRLF.
func lineIndex(content, line string) int {
	offset := 0
	for _, current := range strings.SplitAfter(content, "\n") {
		if strings.TrimSuffix(strings.TrimSuffix(current, "\n"), "\r") == line {
			return offset
		}
		offset += len(current)
	}
	return -1
}

// removeInclude takes the block, and the blank line addInclude put after it,
// out of ~/.ssh/config. It deletes the file and ~/.ssh when login created
// them and they hold nothing else.
func removeInclude(paths Paths) error {
	var record created
	if err := readJSON(paths.Created(), &record); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	target, err := resolveLink(paths.UserSSHConfig())
	if err != nil {
		return err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", target, err)
	}
	content := string(data)
	start, end, found := findBlock(content)
	if found {
		end += lineBreak(content[end:])
		content = content[:start] + content[end:]
	}
	if content == "" && record.SSHConfig {
		if err := os.Remove(target); err != nil {
			return fmt.Errorf("remove %s: %w", target, err)
		}
		if record.SSHDir {
			// Removes ~/.ssh only when it is empty; a directory something
			// else has written to since stays.
			if err := os.Remove(paths.UserSSHDir()); err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
				return fmt.Errorf("remove %s: %w", paths.UserSSHDir(), err)
			}
		}
		return nil
	}
	if !found {
		return nil
	}
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("read %s: %w", target, err)
	}
	return writeAtomic(target, []byte(content), info.Mode().Perm())
}

// IncludePresent is whether ~/.ssh/config holds the helper's block.
func IncludePresent(paths Paths) (bool, error) {
	data, err := os.ReadFile(paths.UserSSHConfig())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", paths.UserSSHConfig(), err)
	}
	_, _, found := findBlock(string(data))
	return found, nil
}
