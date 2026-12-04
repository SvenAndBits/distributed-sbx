package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func (a *API) observeGuestRelays(ctx context.Context, topics []store.Topic) error {
	type batch struct {
		node     nodes.Connected
		query    protocol.LifecycleQuery
		expected map[string]store.LifecycleSnapshot
	}
	groups := map[string]*batch{}
	for _, topic := range topics {
		node, connected := a.Nodes.Get(topic.NodeID)
		if !connected {
			continue
		}
		snapshot, found, err := a.Store.Lifecycle(ctx, topic.ID)
		if err != nil {
			return fmt.Errorf("read relay inspection lifecycle: %w", err)
		}
		// Do not wake stopped guests or inspect another generation's proxy.
		if !found || snapshot.State != lifecycle.StateReady || snapshot.ArmedRelay.Relay == nil || len(snapshot.ArmedRelay.Leases) == 0 {
			continue
		}
		group := groups[topic.NodeID]
		if group == nil {
			group = &batch{node: node, expected: map[string]store.LifecycleSnapshot{}}
			groups[topic.NodeID] = group
		}
		group.expected[topic.ID] = snapshot
		project, err := a.projectDescriptor(ctx, topic.ProjectID)
		if err != nil {
			return err
		}
		group.query.Topics = append(group.query.Topics, protocol.LifecycleTopicQuery{Project: project, TopicID: topic.ID, Generation: snapshot.ResourceGeneration, Repo: topic.Repo, Dir: topic.Dir, InspectRelayProxy: true})
	}
	for _, group := range groups {
		call, cancel := context.WithTimeout(ctx, nodeTimeout)
		var inventory protocol.LifecycleInventory
		err := a.sendJSON(call, group.node, http.MethodPost, "/topic-lifecycle-inventory", group.query, &inventory)
		cancel()
		if err != nil {
			a.log().Warn("could not inspect guest relays", "node", group.node.Record.ID, "error", err)
			continue
		}
		_, err = a.Nodes.WithConnection(ctx, group.node, func(ctx context.Context) error {
			for _, report := range inventory.Reports {
				expected, asked := group.expected[report.TopicID]
				// A stale or unsolicited report cannot certify another topic's health.
				if !asked || report.Daemon != group.node.InstanceID || report.Generation != expected.Generation || report.RelayProxy == nil {
					continue
				}
				if err := a.Store.ObserveRelayProxy(ctx, report.TopicID, report.Generation, expected.Revision, *report.RelayProxy); err != nil {
					return fmt.Errorf("record relay inspection: %w", err)
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("inspect connected guest relays: %w", err)
		}
	}
	return nil
}
