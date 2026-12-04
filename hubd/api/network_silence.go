package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

const projectSilencePoll = time.Minute

type silenceCacheEntry struct {
	snapshot   store.NetworkSilenceSnapshot
	fileHash   string
	generation int64
	nodeID     string
	dir        string
	until      time.Time
}

func safeBatchRule(exact string, known []string, silence *store.NetworkSilenceClassifier) string {
	if exact == "" || len(known) == 0 {
		return ""
	} // Only known, actionable domains enter a batch.
	wide, _ := knownAllowRule(exact)
	if !silence.Overlaps(wide) {
		return wide
	}
	if !silence.Overlaps(exact) {
		return exact
	}
	return ""
}

func suggestedSilenceRule(exact string) string {
	if exact == "" {
		return ""
	} // Incomplete hostname evidence offers no rule.
	rule, _ := knownAllowRule(exact)
	host, port := vault.SplitDestination(rule)
	if port == "" {
		port = "443"
	}
	return host + ":" + port
}

type networkSilenceRequest struct {
	Rule string `json:"rule"`
}

func (a *API) networkSilence(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		var body networkSilenceRequest
		if !read(w, r, &body) {
			return
		}
		if err := vault.ValidateDestination(body.Rule); err != nil {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
			return
		}
		if err := a.Store.ChangeNetworkSilence(r.Context(), body.Rule, r.Method == http.MethodDelete); err != nil {
			a.fail(w, r, "could not change silence rules", err)
			return
		}
	}
	rules, err := a.Store.GlobalNetworkSilence(r.Context())
	if err != nil {
		a.fail(w, r, "could not read silence rules", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, struct {
		Rules []string `json:"rules"`
	}{rules})
}

func (a *API) projectNetworkSilence(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}
	rules, err := a.networkSilenceRules(r.Context(), repo)
	if err != nil {
		a.fail(w, r, "could not read project silence", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, rules)
}

func (a *API) networkSilenceRules(ctx context.Context, repo int64) (store.NetworkSilenceRules, error) {
	rules, err := a.Store.NetworkSilence(ctx, repo)
	if err != nil {
		return rules, fmt.Errorf("read silence rules: %w", err)
	}
	topics, err := a.Store.Topics(ctx)
	if err != nil {
		return rules, fmt.Errorf("read silence topics: %w", err)
	}
	for _, topic := range topics {
		if repo != 0 && topic.ProjectID != repo {
			continue
		}
		hub, configErr := a.sandboxHubConfig(ctx, topic)
		if configErr != nil && !errors.Is(configErr, store.ErrProjectNotFound) {
			return rules, fmt.Errorf("read project configuration: %w", configErr)
		}
		a.silenceMu.Lock()
		cached, present := a.silence[topic.ID]
		a.silenceMu.Unlock()
		if present && cached.generation == hub.Generation && cached.nodeID == topic.NodeID && cached.dir == topic.Dir && a.now().Before(cached.until) {
			rules.Projects = append(rules.Projects, cached.snapshot)
			continue
		}
		entry := store.NetworkSilenceSnapshot{TopicID: topic.ID, NodeID: topic.NodeID, Rules: []string{}}
		stamp, _, err := a.effectiveConfig(ctx, topic)
		if err != nil {
			entry.Error = err.Error()
		} else {
			cfg, decodeErr := sandbox.Decode(stamp.YAML)
			if decodeErr != nil {
				return rules, fmt.Errorf("decode effective silence: %w", decodeErr)
			}
			entry.Rules = append(entry.Rules, cfg.Network.Silence...)
			a.silenceMu.Lock()
			if a.silence == nil {
				a.silence = make(map[string]silenceCacheEntry)
			}
			a.silence[topic.ID] = silenceCacheEntry{snapshot: entry, fileHash: stamp.FileHash, generation: stamp.HubGeneration, nodeID: topic.NodeID, dir: topic.Dir, until: a.now().Add(projectSilencePoll)}
			a.silenceMu.Unlock()
		}
		rules.Projects = append(rules.Projects, entry)
	}
	return rules, nil
}
