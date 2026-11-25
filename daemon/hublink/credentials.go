package hublink

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Credentials is what a node remembers about the hub that claimed it.
//
// It is a separate file from the node's other state because it is a different kind
// of thing: state describes what this machine is running, and losing it costs
// you a list. Losing this costs you the node's identity — the enrollment token
// that created it is spent, so the hub would have to issue another and would
// see a second node appear.
type Credentials struct {
	// Version is what wrote this file. A file with none was written before the
	// field existed and has this shape, so it reads as version 1.
	Version int `json:"version"`

	// Hub is the endpoint these credentials are good for. A node pointed at a
	// different hub is a different node, and must not present this.
	Hub string `json:"hub"`

	// NodeID is what the hub calls this node — and, once it has been claimed,
	// what the node calls itself: it is the identity the operator sees and the
	// one handed to every agent, so a restart must come back as the same node
	// rather than invent a new name nothing else recognises.
	NodeID string `json:"nodeId"`

	// Credential is presented on every connection after the first.
	Credential string `json:"credential"`
}

// CredentialsVersion is the shape of the credential file this daemon writes.
const CredentialsVersion = 1

// LoadCredentials reads the credential file. A missing file is not an error —
// that is a node that has never been claimed.
func LoadCredentials(path string) (Credentials, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Credentials{}, nil
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("read credentials %s: %w", path, err)
	}

	var c Credentials
	if err := json.Unmarshal(raw, &c); err != nil {
		return Credentials{}, fmt.Errorf("parse credentials %s: %w", path, err)
	}

	// This file is the node's identity, so an older daemon that read a newer one
	// and wrote back what it understood could cost the node its name — and the
	// enrollment token that minted it is spent.
	if c.Version > CredentialsVersion {
		return Credentials{}, fmt.Errorf(
			"credentials %s are version %d and this node understands %d: they were written by a "+
				"newer daemon, so they are left alone rather than overwritten",
			path, c.Version, CredentialsVersion,
		)
	}

	return c, nil
}

// Ownership is the user a credential has to belong to for the daemon to read it
// back, when that is not whoever is writing it.
//
// It exists for one case: `sudo distributed-node enroll` on a machine whose
// system unit runs as its own user. Nil means the writer and the reader are the
// same person, which is every other case.
type Ownership struct {
	UID, GID int
}

// SaveCredentials writes the credential file, replacing any earlier one.
//
// The write is atomic, and the file is the node's identity, so it is written
// where only its owner can read it.
func SaveCredentials(path string, c Credentials) error {
	return SaveCredentialsFor(path, c, nil)
}

// SaveCredentialsFor is SaveCredentials for a daemon that is not the process
// writing it.
//
// The hand-over happens on the open file, before the rename — `fchown` on a
// descriptor this process created with O_EXCL, so it names an inode rather than
// a path. That matters because the directory this lands in belongs to the daemon
// user, and under the system unit that user is the one arbitrary agent programs
// run as: a chown by path, done as root, is a chown of whatever that user has
// arranged to be at that path by then.
func SaveCredentialsFor(path string, c Credentials, own *Ownership) error {
	c.Version = CredentialsVersion

	encoded, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	encoded = append(encoded, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".credentials-*.json")
	if err != nil {
		return fmt.Errorf("create temp credentials: %w", err)
	}
	// A file that was successfully renamed is no longer here to remove, so the
	// error is deliberately ignored; the rename is what has to succeed.
	defer os.Remove(tmp.Name()) //nolint:errcheck // see above

	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp credentials: %w", err)
	}

	// Both on the descriptor rather than on the name. Nothing else can be at the
	// other end of an open file, where a path in a directory somebody else owns
	// can be anything by the time it is used.
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("chmod temp credentials: %w", err)
	}
	if own != nil {
		if err := tmp.Chown(own.UID, own.GID); err != nil {
			_ = tmp.Close()

			return fmt.Errorf("give the credentials to the user the daemon runs as: %w", err)
		}
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp credentials: %w", err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace credentials %s: %w", path, err)
	}

	return nil
}
