package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// A sandboxed topic's denied destinations, durably (SBX-14). The node reports
// running totals it aggregates from the runtime fork's deny log; the hub keeps
// them here so a denial stays visible when no operator watched it happen, and
// across node restarts, which reset the node's own totals. Nothing here is
// ever auto-cleared: rows go only when their topic does.

// DenialDestination is what a blocked packet was aimed at, and the identity
// every stored denial is keyed and grouped by: the evidence the runtime saw,
// with nothing about when or how often. It is a type of its own because the
// same six fields decide whether an allow rule can be written, whether one is
// already in force, and which rows sum together across a project's topics.
type DenialDestination = vault.NetworkDestination

// TopicDenial is one destination a topic's sandbox was blocked from reaching,
// as stored: the summed packet count and when it was first and last seen.
type TopicDenial struct {
	DenialDestination
	Count     int
	FirstSeen time.Time
	LastSeen  time.Time
}

// ProjectDenial is one destination summed over every topic of one project, on
// every node: the packets they were blocked from sending, how many topics hit
// it, and the span the whole project saw it over.
type ProjectDenial struct {
	DenialDestination
	SilenceMatches []NetworkSilenceMatch
	Packets        int
	Topics         int
	FirstSeen      time.Time
	LastSeen       time.Time
	// Nodes is one entry per node whose topics were denied this destination —
	// the nodes an allow rule would have to be written on, each with the
	// freshest topic that saw it there to point an operator at.
	Nodes []ProjectDenialNode
}

// ProjectDenialNode is one node a destination was denied on, and the topic
// there that saw it most recently.
type ProjectDenialNode struct {
	NodeID  string
	TopicID string
}

// TopicDenialSaturation is the durable warning that the runtime could not
// identify every denied destination because its bounded limiter was full.
type TopicDenialSaturation struct {
	Count    int
	LastSeen time.Time
}

// TopicNetworkApplied is the hub allow set a topic's last preparation applied.
type TopicNetworkApplied struct {
	// Generation is the hub layer's updated_at unix milliseconds. SQLite retains
	// the old rows and JSON tags so the node's prepared disk remains readable.
	Generation            int64
	AppliedAt             time.Time
	Allow                 []string
	FleetAllow            []string
	EnvironmentGeneration uint64
	FleetAppliedAt        time.Time
}

// RecordTopicNetworkApplied replaces the topic's applied-policy snapshot with
// the newest successful preparation reported by its node. Generation orders
// policy changes; AppliedAt orders repeated applications of the same policy.
func (s *Store) RecordTopicNetworkApplied(
	ctx context.Context, topicID string, applied protocol.TopicNetworkApplied,
) error {
	allow, err := json.Marshal(applied.Allow)
	if err != nil {
		return fmt.Errorf("encode topic %s applied network policy: %w", topicID, err)
	}
	return s.write(ctx, "RecordTopicNetworkApplied", func(tx *sql.Tx) error {
		if err := ValidateFleetNetworkAllow(applied.FleetAllow); err != nil {
			return err
		}
		var fleetCurrent bool
		// Caller validation: Fleet facts must name the current physical environment,
		// not the independently ordered network configuration generation. Null/zero
		// reports carry no Fleet proof and may still report the existing network layer.
		var generation uint64
		err := tx.QueryRowContext(ctx, `SELECT l.generation FROM topic_lifecycles l WHERE l.topic_id=?`, topicID).Scan(&generation)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read applied Fleet environment: %w", err)
		}
		if err == nil {
			// A retained old boot or future environment cannot overwrite current facts.
			if generation != applied.EnvironmentGeneration {
				return nil
			}
			fleetCurrent = true
		} else if applied.FleetAllow != nil || applied.EnvironmentGeneration != 0 {
			// A lifecycle-free topic cannot establish physical Fleet boot authority.
			return nil
		}
		if fleetCurrent {
			var stale bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_network_applied
		WHERE topic_id=? AND environment_generation>=? AND fleet_applied_at>=?)`, topicID, applied.EnvironmentGeneration, Stamp(applied.AppliedAt)).Scan(&stale); err != nil {
				return fmt.Errorf("check applied Fleet report order: %w", err)
			}
			// A late report cannot replace a newer physical boot's facts, even when
			// it claims a greater network configuration generation.
			if stale {
				return nil
			}
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO topic_network_applied (topic_id, generation, applied_at, allow_json)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT (topic_id) DO UPDATE SET
		   generation = excluded.generation,
		   applied_at = excluded.applied_at,
		   allow_json = excluded.allow_json
		 WHERE excluded.generation > topic_network_applied.generation
		    OR (excluded.generation = topic_network_applied.generation
		        AND excluded.applied_at > topic_network_applied.applied_at)`,
			topicID, applied.Generation, Stamp(applied.AppliedAt), string(allow),
		); err != nil {
			return fmt.Errorf("record topic %s applied network policy: %w", topicID, err)
		}
		fleetAllow, err := json.Marshal(applied.FleetAllow)
		if err != nil {
			return fmt.Errorf("encode applied Fleet rules: %w", err)
		}
		// Fleet boot evidence is timestamp ordered within its current environment and
		// must not inherit the network overlay's independent ordering domain.
		if fleetCurrent {
			if _, err := tx.ExecContext(ctx, `UPDATE topic_network_applied SET fleet_allow_json=?, environment_generation=?, fleet_applied_at=?
	WHERE topic_id=? AND (environment_generation<? OR fleet_applied_at<?)`, string(fleetAllow), applied.EnvironmentGeneration, Stamp(applied.AppliedAt), topicID, applied.EnvironmentGeneration, Stamp(applied.AppliedAt)); err != nil {
				return fmt.Errorf("record applied Fleet network: %w", err)
			}
		}
		return nil
	})
}

// TopicNetworkApplied returns the latest applied-policy snapshot, when the
// node has reported one.
func (s *Store) TopicNetworkApplied(
	ctx context.Context, topicID string,
) (TopicNetworkApplied, bool, error) {
	var applied TopicNetworkApplied
	var at, allow, fleetAllow, fleetAt string
	err := s.readers.QueryRowContext(
		ctx,
		`SELECT generation, applied_at, allow_json, fleet_allow_json, environment_generation, fleet_applied_at
		 FROM topic_network_applied WHERE topic_id = ?`, topicID,
	).Scan(&applied.Generation, &at, &allow, &fleetAllow, &applied.EnvironmentGeneration, &fleetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TopicNetworkApplied{}, false, nil
	}
	if err != nil {
		return TopicNetworkApplied{}, false, fmt.Errorf(
			"read topic %s applied network policy: %w", topicID, err,
		)
	}
	applied.AppliedAt = Time(at)
	applied.FleetAppliedAt = Time(fleetAt)
	if err := json.Unmarshal([]byte(fleetAllow), &applied.FleetAllow); err != nil {
		return TopicNetworkApplied{}, false, fmt.Errorf("decode applied Fleet network: %w", err)
	}
	if err := json.Unmarshal([]byte(allow), &applied.Allow); err != nil {
		return TopicNetworkApplied{}, false, fmt.Errorf(
			"decode topic %s applied network policy: %w", topicID, err,
		)
	}
	return applied, true, nil
}

// TopicFleetNetworkAllow is desired exact TCP egress, independent of approvals
// and archived signing authority. VM rules change only on an explicit boot.
func (s *Store) TopicFleetNetworkAllow(ctx context.Context, topicID string) ([]string, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT m.endpoint,m.port FROM fleet_machines m
	JOIN topic_fleet_shares s ON s.machine_id=m.id JOIN topics t ON t.id=s.topic_id
	JOIN fleet_machine_nodes n ON n.machine_id=m.id AND n.node_id=t.node_id
	WHERE t.id=? AND s.policy!='deny'`, topicID)
	if err != nil {
		return nil, fmt.Errorf("read desired Fleet network: %w", err)
	}
	defer func() { _ = rows.Close() }()
	rules := []string{}
	for rows.Next() {
		var host string
		var port int
		if err := rows.Scan(&host, &port); err != nil {
			return nil, fmt.Errorf("read desired Fleet destination: %w", err)
		}
		if err := fleet.ValidateEndpoint(host, port); err != nil {
			return nil, fmt.Errorf("validate stored Fleet destination: %w", err)
		}
		rules = append(rules, net.JoinHostPort(host, strconv.Itoa(port)))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read desired Fleet destinations: %w", err)
	}
	slices.Sort(rules)
	return slices.Compact(rules), nil
}

// ValidateFleetNetworkAllow accepts only the exact endpoint:port rules emitted
// by the Fleet node integration, including IP literals (unlike vault rules).
func ValidateFleetNetworkAllow(rules []string) error {
	for _, rule := range rules {
		host, text, err := net.SplitHostPort(rule)
		if err != nil {
			return fmt.Errorf("fleet network rule must name an exact endpoint and port: %w", err)
		}
		port, err := strconv.Atoi(text)
		if err != nil {
			return errors.New("fleet network port must be between 1 and 65535")
		}
		if err := fleet.ValidateEndpoint(host, port); err != nil {
			return fmt.Errorf("validate Fleet network endpoint: %w", err)
		}
	}
	return nil
}

// RecordTopicDenials folds one node report into the topic's stored denials,
// upserting by destination. The report carries the node's whole running total
// on every report, so each row keeps the last total it folded (`reported`) as
// the base: a total at or above it grows the count by the delta — same daemon
// run, fresher sum — while a smaller one is a restart, counting from zero
// again, and is added whole. Either way the new total becomes the base, which
// keeps every in-order sequence linear. Accepted imprecision: a same-run
// report arriving late and out of order, with a total under the base, is
// indistinguishable from a restart and folds once as if it were new denials —
// exactness there would need per-run identity on the wire, which this
// aggregate deliberately does not carry. An empty report changes nothing; it
// never means "cleared".
func (s *Store) RecordTopicDenials(
	ctx context.Context, topicID string, hosts []protocol.DeniedHost,
	saturation *protocol.DenialSaturation,
) error {
	if len(hosts) == 0 && saturation == nil {
		return nil
	}

	return s.write(ctx, "RecordTopicDenials", func(tx *sql.Tx) error {
		for _, host := range hosts {
			seen := host.LastSeen
			if seen.IsZero() {
				seen = s.now()
			}
			if _, err := tx.ExecContext(
				ctx,
				`INSERT INTO topic_denials
			   (topic_id, direction, protocol, peer_kind, peer, port, hostname,
			    count, reported, first_seen, last_seen)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (topic_id, direction, protocol, peer_kind, peer, port, hostname) DO UPDATE SET
			   count = CASE WHEN excluded.reported >= reported
			           THEN count + excluded.reported - reported
			           ELSE count + excluded.reported END,
			   reported = excluded.reported,
			   last_seen = MAX(last_seen, excluded.last_seen)`,
				topicID, host.Direction, host.Protocol, host.PeerKind, host.Peer, host.Port, host.Hostname,
				host.Count, host.Count, Stamp(seen), Stamp(seen),
			); err != nil {
				return fmt.Errorf("record topic %s denials: %w", topicID, err)
			}
		}
		if saturation != nil {
			seen := saturation.LastSeen
			if seen.IsZero() {
				seen = s.now()
			}
			if _, err := tx.ExecContext(
				ctx,
				`INSERT INTO topic_denial_saturation (topic_id, count, reported, last_seen)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT (topic_id) DO UPDATE SET
			   count = CASE WHEN excluded.reported >= reported
			           THEN count + excluded.reported - reported
			           ELSE count + excluded.reported END,
			   reported = excluded.reported,
			   last_seen = MAX(last_seen, excluded.last_seen)`,
				topicID, saturation.Count, saturation.Count, Stamp(seen),
			); err != nil {
				return fmt.Errorf("record topic %s denial saturation: %w", topicID, err)
			}
		}

		return nil
	})
}

// TopicDenialSaturation returns the topic's durable runtime-saturation warning.
func (s *Store) TopicDenialSaturation(
	ctx context.Context, topicID string,
) (TopicDenialSaturation, bool, error) {
	var saturation TopicDenialSaturation
	var last string
	err := s.readers.QueryRowContext(
		ctx,
		`SELECT count, last_seen FROM topic_denial_saturation WHERE topic_id = ?`, topicID,
	).Scan(&saturation.Count, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return TopicDenialSaturation{}, false, nil
	}
	if err != nil {
		return TopicDenialSaturation{}, false, fmt.Errorf(
			"read topic %s denial saturation: %w", topicID, err,
		)
	}
	saturation.LastSeen = Time(last)
	return saturation, true, nil
}

// TopicDenials is everything stored about one topic's denied destinations,
// freshest first.
func (s *Store) TopicDenials(ctx context.Context, topicID string) ([]TopicDenial, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT direction, protocol, peer_kind, peer, port, hostname, count, first_seen, last_seen
		 FROM topic_denials WHERE topic_id = ?
		 ORDER BY last_seen DESC, hostname, peer, port, direction, protocol, peer_kind`,
		topicID,
	)
	if err != nil {
		return nil, fmt.Errorf("read topic %s denials: %w", topicID, err)
	}
	defer func() { _ = rows.Close() }()

	denials := []TopicDenial{}
	for rows.Next() {
		var denial TopicDenial
		var first, last string
		if err := rows.Scan(
			&denial.Direction, &denial.Protocol, &denial.PeerKind,
			&denial.Peer, &denial.Port, &denial.Hostname, &denial.Count, &first, &last,
		); err != nil {
			return nil, fmt.Errorf("read topic %s denials: %w", topicID, err)
		}
		denial.FirstSeen, denial.LastSeen = Time(first), Time(last)
		denials = append(denials, denial)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read topic %s denials: %w", topicID, err)
	}

	return denials, nil
}

// DeniedTopics is how many unsilenced historical destinations each topic has, for the
// overview's badge — one query for the whole page rather than one per row.
// Topics with none are absent.
func (s *Store) DeniedTopics(ctx context.Context, silence NetworkSilenceRules) (map[string]int, error) {
	rows, err := s.readers.QueryContext(
		ctx, "SELECT topic_id, direction, protocol, peer_kind, peer, port, hostname FROM topic_denials",
	)
	if err != nil {
		return nil, fmt.Errorf("count denied topics: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type entry struct {
		topic string
		dest  DenialDestination
	}
	var entries []entry
	for rows.Next() {
		var topic string
		var dest DenialDestination
		if err := rows.Scan(&topic, &dest.Direction, &dest.Protocol, &dest.PeerKind, &dest.Peer, &dest.Port, &dest.Hostname); err != nil {
			return nil, fmt.Errorf("count denied topics: %w", err)
		}
		entries = append(entries, entry{topic, dest})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count denied topics: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close denied topics: %w", err)
	}
	classifier, err := silence.Classifier()
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, entry := range entries {
		if !classifier.Silenced(entry.topic, entry.dest) {
			counts[entry.topic]++
		}
	}

	return counts, nil
}

// ProjectDenials is every destination the project's topics were blocked from
// reaching, summed across all of them wherever they run, freshest first. A
// project is a repository, and its topics are spread over the nodes
// that hold a checkout of it: the same destination denied on three machines is
// one fact about the project, and one thing to allow.
//
// The per-destination node list is what makes it actionable — an allow rule is
// node-local, so allowing a destination for a project means writing it on each
// node whose topics were denied it. The topic named for a node is the freshest
// one that saw it there, so the operator has somewhere to look.
// Silence partitions each topic's evidence before aggregation; one destination
// may therefore have both a silenced and an unsilenced bucket.
func (s *Store) ProjectDenials(ctx context.Context, repo int64, silence NetworkSilenceRules) ([]ProjectDenial, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT d.direction, d.protocol, d.peer_kind, d.peer, d.port, d.hostname,
		        d.count, d.first_seen, d.last_seen, t.node_id, d.topic_id
		 FROM topic_denials d JOIN topics t ON t.id = d.topic_id
		 WHERE t.project_id = ?
		 ORDER BY d.last_seen DESC,
		          d.hostname, d.peer, d.port, d.direction, d.protocol, d.peer_kind, d.topic_id`,
		repo,
	)
	if err != nil {
		return nil, fmt.Errorf("read project %d denials: %w", repo, err)
	}
	defer func() { _ = rows.Close() }()

	type entry struct {
		denial ProjectDenial
		node   ProjectDenialNode
	}
	var entries []entry
	type bucket struct {
		destination DenialDestination
		silenced    bool
	}
	for rows.Next() {
		var denial ProjectDenial
		var first, last string
		var node ProjectDenialNode
		if err := rows.Scan(
			&denial.Direction, &denial.Protocol, &denial.PeerKind,
			&denial.Peer, &denial.Port, &denial.Hostname,
			&denial.Packets, &first, &last, &node.NodeID, &node.TopicID,
		); err != nil {
			return nil, fmt.Errorf("read project %d denials: %w", repo, err)
		}
		denial.FirstSeen, denial.LastSeen = Time(first), Time(last)
		entries = append(entries, entry{denial, node})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read project %d denials: %w", repo, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close project %d denials: %w", repo, err)
	}
	classifier, err := silence.Classifier()
	if err != nil {
		return nil, err
	}
	denials := []ProjectDenial{}
	at := map[bucket]int{}
	for _, entry := range entries {
		denial, node := entry.denial, entry.node
		denial.SilenceMatches = classifier.Matches(node.TopicID, denial.DenialDestination)
		key := bucket{denial.DenialDestination, len(denial.SilenceMatches) > 0}
		index, exists := at[key]
		if !exists {
			denial.Topics = 1
			denial.Nodes = []ProjectDenialNode{node}
			at[key] = len(denials)
			denials = append(denials, denial)
			continue
		}
		aggregate := &denials[index]
		aggregate.Packets += denial.Packets
		aggregate.Topics++
		if denial.FirstSeen.Before(aggregate.FirstSeen) {
			aggregate.FirstSeen = denial.FirstSeen
		}
		if !slices.ContainsFunc(aggregate.Nodes, func(n ProjectDenialNode) bool { return n.NodeID == node.NodeID }) {
			aggregate.Nodes = append(aggregate.Nodes, node)
		}
		for _, match := range denial.SilenceMatches {
			if !slices.Contains(aggregate.SilenceMatches, match) {
				aggregate.SilenceMatches = append(aggregate.SilenceMatches, match)
			}
		}
	}
	for i := range denials {
		slices.SortFunc(denials[i].Nodes, func(a, b ProjectDenialNode) int {
			if a.NodeID < b.NodeID {
				return -1
			}
			if a.NodeID > b.NodeID {
				return 1
			}
			return 0
		})
	}

	return denials, nil
}
