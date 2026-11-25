package storage

import (
	"context"
	"encoding/json"
	"errors"
)

// SetReserve publishes the authoritative node-wide reserve. Existing active
// disks are retained even if raising the reserve prevents further admission.
// Every Store instance reads this value under the shared manifest lock.
func (s *Store) SetReserve(ctx context.Context, bytes int64) error {
	if bytes < 0 {
		return errors.New("negative host reserve")
	}
	return s.locked(ctx, func(j *journal) error {
		j.ReserveBytes = &bytes
		return s.save(j)
	})
}

// CheckAdmission admits runtime-only work, including Docker-OFF boots. The
// inventory callback must already include the caller's pending root reservation.
func (s *Store) CheckAdmission(ctx context.Context) error {
	return s.locked(ctx, func(j *journal) error { return s.admission(ctx, j, 0) })
}

// BindMetadata durably associates caller-owned logical identities with artifacts.
// It runs after Claim/Release and before activation; custody prevents stale binds.
func (s *Store) BindMetadata(ctx context.Context, token Token, metadata Metadata) error {
	return s.locked(ctx, func(j *journal) error {
		r, err := custody(j, token)
		if err != nil {
			return err
		}
		// Applied settings cannot be rewritten beneath an attached execution.
		if r.Active {
			return ErrStopped
		}
		if metadata.Version != metadataVersion || metadata.WorkingIdentity == "" || metadata.VolumeIdentity == "" || metadata.VolumeIncarnation == 0 || !json.Valid(metadata.AppliedSettings) {
			return errors.New("invalid storage metadata association")
		}
		metadata.AppliedSettings = append(json.RawMessage(nil), metadata.AppliedSettings...)
		r.Metadata = &metadata
		return s.save(j)
	})
}

// RecoverFilesystem repairs only a copied, acknowledged-detached artifact. The
// original remains published until the repaired copy passes offline verification.
func (s *Store) RecoverFilesystem(ctx context.Context, proof Stopped, kind Kind) (Resources, error) {
	var result Resources
	err := s.locked(ctx, func(j *journal) error {
		r, err := stopped(j, proof)
		if err != nil {
			return err
		}
		slot, err := disk(r, kind)
		if err != nil {
			return err
		}
		if *slot == nil {
			return ErrInventory
		}
		if _, ok := s.backend.(RecoveryBackend); !ok {
			return errors.New("disk backend does not support detached recovery")
		}
		r.Active = false
		if err := s.publishDisk(ctx, j, r, kind, (*slot).Capacity, true, nil); err != nil {
			return err
		}
		result = clone(r)
		return nil
	})
	return result, err
}
