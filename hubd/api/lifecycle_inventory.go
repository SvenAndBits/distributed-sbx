package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// lifecycleInventoryBatches accounts for the exact wrapper, entries and commas.
func lifecycleInventoryBatches(query protocol.LifecycleQuery) ([]protocol.LifecycleQuery, error) {
	empty, err := json.Marshal(protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{}})
	if err != nil {
		return nil, fmt.Errorf("encode inventory wrapper: %w", err)
	}
	var batches []protocol.LifecycleQuery
	batch := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{}}
	size := len(empty)
	for _, topic := range query.Topics {
		encoded, err := json.Marshal(topic)
		if err != nil {
			return nil, fmt.Errorf("encode inventory topic %s: %w", topic.TopicID, err)
		}
		// A single entry cannot be split without losing its operation evidence.
		if len(empty)+len(encoded) > protocol.MaxSandboxCommandBytes {
			return nil, fmt.Errorf("inventory topic %s exceeds %d bytes", topic.TopicID, protocol.MaxSandboxCommandBytes)
		}
		comma := 0
		if len(batch.Topics) > 0 {
			comma = 1
		}
		if size+comma+len(encoded) > protocol.MaxSandboxCommandBytes {
			batches = append(batches, batch)
			batch = protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{}}
			size, comma = len(empty), 0
		}
		batch.Topics = append(batch.Topics, topic)
		size += comma + len(encoded)
	}
	if len(batch.Topics) > 0 {
		batches = append(batches, batch)
	}
	return batches, nil
}

func (a *API) sendLifecycleInventory(ctx context.Context, node nodes.Connected, query protocol.LifecycleQuery, consume func(protocol.LifecycleInventory) error) error {
	batches, err := lifecycleInventoryBatches(query)
	if err != nil {
		return err
	}
	for _, batch := range batches {
		if err := a.reconciliationCurrent(ctx, node); err != nil {
			return err
		}
		var answer protocol.LifecycleInventory
		callCtx, cancel := context.WithTimeout(ctx, nodeTimeout)
		err := a.sendJSON(callCtx, node, http.MethodPost, "/topic-lifecycle-inventory", batch, &answer)
		cancel()
		if stopped := a.reconciliationCurrent(ctx, node); stopped != nil {
			return stopped
		}
		if err != nil {
			return fmt.Errorf("read topic lifecycle inventory: %w", err)
		}
		// Initial and confirmation callers apply their response fences per batch.
		if err := consume(answer); err != nil {
			return err
		}
	}
	return nil
}
