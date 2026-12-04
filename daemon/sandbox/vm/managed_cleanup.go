//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// CleanupDockerStorage deletes exact listed logical identities at or below the
// generation fence. Volume incarnations are independent of that fence.
func (m *Manager) CleanupDockerStorage(ctx context.Context, topic string, generation uint64, working, volumes []string) (protocol.CleanupResult, protocol.CleanupResult) {
	fail := func(ids []string, err error) protocol.CleanupResult {
		if len(ids) == 0 {
			return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
		}
		return protocol.CleanupResult{Outcome: protocol.CleanupFailed, Code: "docker-storage", Message: err.Error(), Leftovers: ids}
	}
	workingErr := validateCleanupDiskIDs(topic, generation, storage.Working, working)
	volumeErr := validateCleanupDiskIDs(topic, generation, storage.Volumes, volumes)
	results := [2]protocol.CleanupResult{}
	ids := [2][]string{working, volumes}
	for i, err := range []error{workingErr, volumeErr} {
		// Caller validation applies even when the store has no topic record.
		if err != nil || len(ids[i]) == 0 {
			results[i] = fail(ids[i], err)
		}
	}
	failPending := func(err error) (protocol.CleanupResult, protocol.CleanupResult) {
		for i := range results {
			if results[i].Outcome == "" {
				results[i] = fail(ids[i], err)
			}
		}
		return results[0], results[1]
	}
	// Empty or invalid categories cannot authorize any storage operation.
	if results[0].Outcome != "" && results[1].Outcome != "" {
		return results[0], results[1]
	}
	// Node cleanup holds the topic operation lock and durable deletion fence;
	// this generation lock alone does not serialize custody across generations.
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return failPending(err)
	}
	defer release()
	if m.storage == nil {
		err := fmt.Errorf("managed storage store is not configured")
		return failPending(err)
	}
	observed, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return failPending(err)
	}
	// A stale deletion must not touch disks after custody changes, even if the
	// logical volume name survives a root-generation change.
	if observed.Resources.Token.Generation > generation {
		return failPending(fmt.Errorf("managed disk custody generation %d exceeds cleanup fence %d", observed.Resources.Token.Generation, generation))
	}
	artifacts := [2]*storage.Artifact{observed.Resources.Working, observed.Resources.Volumes}
	kinds := [2]storage.Kind{storage.Working, storage.Volumes}
	for i, artifact := range artifacts {
		if results[i].Outcome != "" {
			continue
		}
		// An intact single-pair store proves absence without logical metadata.
		if artifact == nil {
			results[i] = protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
			continue
		}
		metadata := observed.Resources.Metadata
		// Physical data requires a valid bound identity; never infer ownership
		// from the cleanup request or repair missing metadata during deletion.
		if metadata == nil || metadata.Version != 1 {
			results[i] = fail(ids[i], fmt.Errorf("managed %s disk has no valid bound metadata", kinds[i]))
			continue
		}
		logical := metadata.WorkingIdentity
		valid := observed.Resources.Token.Generation > 0 && logical == protocol.DockerWorkingResourceIdentity(topic, observed.Resources.Token.Generation)
		if kinds[i] == storage.Volumes {
			logical = metadata.VolumeIdentity
			valid = metadata.VolumeIncarnation > 0 && logical == protocol.DockerVolumeResourceIdentity(topic, metadata.VolumeIncarnation)
		}
		// Only membership of the exact owned identity authorizes its removal;
		// additional older canonical identities describe absent working disks.
		if !valid || !slices.Contains(ids[i], logical) {
			results[i] = fail(ids[i], fmt.Errorf("cleanup does not name the exact owned %s disk", kinds[i]))
		}
	}
	// Rejected or omitted ownership cannot authorize stopping an execution or
	// releasing physical disks. Artifact-free claims still take the stop path.
	if results[0].Outcome != "" && results[1].Outcome != "" && (artifacts[0] != nil || artifacts[1] != nil) {
		return results[0], results[1]
	}
	// Claimed records can precede Ensure, so even inactive records require a
	// conservative runtime stop at the observed generation before release.
	if observed.Resources.Token.Topic == "" {
		return results[0], results[1]
	}
	if err := m.stop(ctx, topic, observed.Resources.Token.Generation); err != nil {
		return failPending(err)
	}
	stopped := storage.Stopped{Token: observed.Resources.Token, Acknowledged: true}
	if err := m.storage.Release(ctx, stopped); err != nil {
		return failPending(err)
	}
	for i, artifact := range artifacts {
		if results[i].Outcome != "" {
			continue
		}
		if err := m.storage.DeleteExact(ctx, stopped, kinds[i], artifact.ID); err != nil {
			results[i] = fail(ids[i], err)
		} else {
			results[i] = protocol.CleanupResult{Outcome: protocol.CleanupRemoved}
		}
	}
	return results[0], results[1]
}

func validateCleanupDiskIDs(topic string, fence uint64, kind storage.Kind, ids []string) error {
	for _, id := range ids {
		valid := false
		if kind == storage.Working {
			ownedTopic, generation, ok := protocol.ParseTopicResourceIdentity(strings.TrimPrefix(id, "distributed-docker-working-"))
			valid = ok && ownedTopic == topic && generation > 0 && generation <= fence && id == protocol.DockerWorkingResourceIdentity(topic, generation)
		} else {
			prefix := strings.TrimSuffix(protocol.DockerVolumeResourceIdentity(topic, 0), "0")
			suffix, ok := strings.CutPrefix(id, prefix)
			incarnation, err := strconv.ParseUint(suffix, 10, 64)
			valid = ok && err == nil && incarnation > 0 && id == protocol.DockerVolumeResourceIdentity(topic, incarnation)
		}
		// Caller validation rejects cross-topic and noncanonical identities even
		// if no physical artifact exists for the requested category.
		if !valid {
			return fmt.Errorf("invalid %s cleanup identity %q for topic %s at generation fence %d", kind, id, topic, fence)
		}
	}
	return nil
}
