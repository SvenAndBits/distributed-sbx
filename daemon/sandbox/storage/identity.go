package storage

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
)

// readUUID reads immutable superblock identity fields without running fsck or
// observing mutable allocation/checksum fields on an attached filesystem.
func readUUID(path string) (uuid string, resultErr error) {
	if _, err := regular(path); err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open ext4 identity: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	const superblockOffset = 1024
	const magicOffset = 56
	const uuidOffset = 104
	var magic [2]byte
	var id [16]byte
	if _, err := f.ReadAt(magic[:], superblockOffset+magicOffset); err != nil {
		return "", fmt.Errorf("read ext4 magic: %w", err)
	}
	if binary.LittleEndian.Uint16(magic[:]) != 0xef53 {
		return "", fmt.Errorf("%w: not an ext4 artifact", ErrInventory)
	}
	if _, err := f.ReadAt(id[:], superblockOffset+uuidOffset); err != nil {
		return "", fmt.Errorf("read ext4 UUID: %w", err)
	}
	if id == [16]byte{} {
		return "", fmt.Errorf("%w: empty ext4 UUID", ErrInventory)
	}
	return hex.EncodeToString(id[:]), nil
}
