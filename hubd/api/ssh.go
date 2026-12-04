package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

type SSHRegistration struct {
	Authentication string `json:"authentication"`
	Signing        string `json:"signing"`
}

type SSHSettingsStatus struct {
	sshkeys.Snapshot
	Registration map[string]SSHRegistration `json:"registration"`
}

// sshReconciliation is published before registry insertion. Completion precedes
// lifecycle delivery, which can itself make SSH requests during preparation.
// reconciled is written once, before closing done; readers receive done first.
type sshReconciliation struct {
	node       nodes.Connected
	done       chan struct{}
	reconciled bool
}

const (
	sshSignBodyLimit     = (sshkeys.MaxSignDataBytes+2)/3*4 + maxBody
	sshSettingsBodyLimit = sshkeys.MaxSnapshotBytes + maxBody
	sshImportBodyLimit   = 2*sshkeys.MaxPrivateKeyBytes + maxBody
)

func readSSH(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	raw, ok := bodyLimit(w, r, limit)
	if !ok {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	// SSH callers send objects, not null or an empty-body default.
	if len(trimmed) == 0 || trimmed[0] != '{' {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "SSH request must be a JSON object"})
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "unreadable SSH request"})
		return false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "SSH request must contain one JSON object"})
		return false
	}
	return true
}

// sshNode checks the authenticated instance, not just the stable enrollment ID.
// Reads recheck it before delivery; acknowledgment holds it through its commit.
func (a *API) sshNode(w http.ResponseWriter, r *http.Request) (nodes.Connected, bool) {
	nodeID, reported := nodes.Reporting(r.Context())
	instanceID, instanceReported := nodes.ReportingInstance(r.Context())
	current, connected := a.Nodes.Get(nodeID)
	if !reported || !instanceReported || instanceID == "" || !connected || current.InstanceID != instanceID {
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "SSH access requires the current node instance's tunnel"})
		return nodes.Connected{}, false
	}
	gate := a.gate(nodeID)
	gate.sshMu.Lock()
	barrier := gate.sshBarrier
	gate.sshMu.Unlock()
	// Absence is not readiness. A barrier belongs to this connection, not just
	// this daemon: same-instance reconnects must reconcile their inventory too.
	if barrier == nil || barrier.node.BaseURL != current.BaseURL || barrier.node.InstanceID != current.InstanceID {
		auth.WriteJSON(w, http.StatusServiceUnavailable, auth.Problem{Error: "SSH is waiting for this connection's lifecycle reconciliation"})
		return nodes.Connected{}, false
	}
	select {
	case <-barrier.done:
	case <-r.Context().Done():
		auth.WriteJSON(w, http.StatusServiceUnavailable, auth.Problem{Error: "SSH lifecycle reconciliation did not complete"})
		return nodes.Connected{}, false
	}
	if !barrier.reconciled {
		auth.WriteJSON(w, http.StatusServiceUnavailable, auth.Problem{Error: "SSH lifecycle reconciliation failed"})
		return nodes.Connected{}, false
	}
	if !a.sshStillCurrent(w, r, current) {
		return nodes.Connected{}, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return current, true
}

func (a *API) sshStillCurrent(w http.ResponseWriter, r *http.Request, node nodes.Connected) bool {
	current, connected := a.Nodes.Get(node.Record.ID)
	// Recheck the exact connection before delivering non-mutating results.
	if r.Context().Err() != nil || !connected || current.InstanceID != node.InstanceID || current.BaseURL != node.BaseURL {
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "SSH connection was superseded"})
		return false
	}
	return true
}

func (a *API) sshContext(w http.ResponseWriter, r *http.Request) {
	node, ok := a.sshNode(w, r)
	if !ok {
		return
	}
	var request sshkeys.ContextRequest
	if !readSSH(w, r, &request, maxBody) {
		return
	}
	state, err := a.Store.TopicSSHContext(r.Context(), node.Record.ID, request.TopicID, request.Generation)
	if !a.sshStillCurrent(w, r, node) {
		return
	}
	if err != nil {
		a.sshFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, state)
}

func (a *API) applySSH(w http.ResponseWriter, r *http.Request) {
	node, ok := a.sshNode(w, r)
	if !ok {
		return
	}
	var request sshkeys.BindingRequest
	if !readSSH(w, r, &request, maxBody) {
		return
	}
	var application sshkeys.Application
	current, err := a.Nodes.WithConnection(r.Context(), node, func(ctx context.Context) error {
		var err error
		application, err = a.Store.AcknowledgeTopicSSH(ctx, node.Record.ID, request.TopicID, request.Binding)
		if err != nil {
			return fmt.Errorf("acknowledge SSH application on the current connection: %w", err)
		}
		return nil
	})
	if !current {
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "SSH connection was superseded before application"})
		return
	}
	if err != nil {
		a.sshFailure(w, r, err)
		return
	}
	// The commit and instance check have one serialization point. Once committed,
	// answer success rather than reporting a post-commit 403 that suggests rollback.
	// Network delivery is outside the registry lock; a closed tunnel may lose it.
	auth.WriteJSON(w, http.StatusOK, application)
}

func (a *API) sshIdentities(w http.ResponseWriter, r *http.Request) {
	node, ok := a.sshNode(w, r)
	if !ok {
		return
	}
	var request sshkeys.BindingRequest
	if !readSSH(w, r, &request, maxBody) {
		return
	}
	keys, err := a.Store.TopicSSHIdentities(r.Context(), node.Record.ID, request.TopicID, request.Binding)
	if !a.sshStillCurrent(w, r, node) {
		return
	}
	if err != nil {
		a.sshFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, sshkeys.IdentitiesResponse{Keys: keys})
}

func (a *API) signSSH(w http.ResponseWriter, r *http.Request) {
	node, ok := a.sshNode(w, r)
	if !ok {
		return
	}
	var request sshkeys.SignRequest
	if !readSSH(w, r, &request, sshSignBodyLimit) {
		return
	}
	// A node's payload is bounded before any private key is decrypted or used.
	if len(request.Data) > sshkeys.MaxSignDataBytes {
		auth.WriteJSON(w, http.StatusRequestEntityTooLarge, auth.Problem{Error: "SSH signing payload is too large"})
		return
	}
	signature, err := a.Store.SignTopicSSH(r.Context(), node.Record.ID, request.TopicID, request.Binding, request.KeyID, request.Data, request.Flags)
	if !a.sshStillCurrent(w, r, node) {
		return
	}
	if err != nil {
		a.sshFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, sshkeys.SignResponse{Format: signature.Format, Blob: signature.Blob})
}

type importSSHKeyRequest struct {
	Revision   *uint64 `json:"revision"`
	Label      string  `json:"label"`
	PrivateKey string  `json:"privateKey"`
	Passphrase string  `json:"passphrase"`
}

func (a *API) importSSHKey(w http.ResponseWriter, r *http.Request) {
	var request importSSHKeyRequest
	if !readSSH(w, r, &request, sshImportBodyLimit) {
		return
	}
	if request.Revision == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "SSH changes require a revision"})
		return
	}
	if _, err := a.Store.ImportSSHKey(r.Context(), *request.Revision, request.Label, []byte(request.PrivateKey), []byte(request.Passphrase)); err != nil {
		a.sshFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type updateSSHSettingsRequest struct {
	Revision *uint64           `json:"revision"`
	Settings *sshkeys.Settings `json:"settings"`
}

func (a *API) updateSSHSettings(w http.ResponseWriter, r *http.Request) {
	var request updateSSHSettingsRequest
	if !readSSH(w, r, &request, sshSettingsBodyLimit) {
		return
	}
	if request.Revision == nil || request.Settings == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "SSH changes require a revision and settings"})
		return
	}
	if _, err := a.Store.UpdateSSHSettings(r.Context(), *request.Revision, *request.Settings); err != nil {
		a.sshFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type scanSSHHostRequest struct {
	Host string `json:"host"`
}

// scanSSHHost dials a host or explicit host:port from the hub and answers with the host
// keys it offered, as known_hosts lines with their fingerprints, for the
// operator to check against the server's published ones and adopt. Nothing is
// stored: adopting is a settings write like any other. sshkeys.ScanHost holds
// the guard on what the hub will dial.
func (a *API) scanSSHHost(w http.ResponseWriter, r *http.Request) {
	var request scanSSHHostRequest
	if !readSSH(w, r, &request, maxBody) {
		return
	}
	keys, err := sshkeys.ScanHost(r.Context(), request.Host)
	switch {
	case errors.Is(err, sshkeys.ErrScanRefused):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	case errors.Is(err, sshkeys.ErrScanUnreachable):
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: err.Error()})
		return
	case err != nil:
		a.sshFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, struct {
		Host string            `json:"host"`
		Keys []sshkeys.HostKey `json:"keys"`
	}{Host: strings.TrimSpace(request.Host), Keys: keys})
}

type deleteSSHKeyRequest struct {
	Revision *uint64 `json:"revision"`
}

func (a *API) deleteSSHKey(w http.ResponseWriter, r *http.Request) {
	var request deleteSSHKeyRequest
	if !readSSH(w, r, &request, maxBody) {
		return
	}
	if request.Revision == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "SSH changes require a revision"})
		return
	}
	if _, err := a.Store.DeleteSSHKey(r.Context(), *request.Revision, r.PathValue("keyId")); err != nil {
		a.sshFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) sshFailure(w http.ResponseWriter, r *http.Request, err error) {
	status, message := http.StatusInternalServerError, "SSH operation failed"
	switch {
	case errors.Is(err, store.ErrStaleRevision):
		status, message = http.StatusConflict, "SSH settings changed; refresh before saving"
	case errors.Is(err, store.ErrSSHDuplicate):
		status, message = http.StatusConflict, store.ErrSSHDuplicate.Error()
	case errors.Is(err, store.ErrSSHKeySelected):
		status, message = http.StatusConflict, store.ErrSSHKeySelected.Error()
	case errors.Is(err, store.ErrSSHKeyNotFound):
		status, message = http.StatusNotFound, store.ErrSSHKeyNotFound.Error()
	case errors.Is(err, store.ErrSSHBinding):
		status, message = http.StatusForbidden, store.ErrSSHBinding.Error()
	case errors.Is(err, store.ErrSSHStateMissing), errors.Is(err, store.ErrNoLifecycle):
		status, message = http.StatusConflict, store.ErrSSHStateMissing.Error()
	case errors.Is(err, store.ErrSecretsUnavailable):
		status, message = http.StatusServiceUnavailable, store.ErrSecretsUnavailable.Error()
	case errors.Is(err, store.ErrSSHCorrupt):
		message = store.ErrSSHCorrupt.Error()
	case errors.Is(err, sshkeys.ErrInvalidKey), errors.Is(err, sshkeys.ErrUnsupportedKey), errors.Is(err, sshkeys.ErrPassphrase), errors.Is(err, sshkeys.ErrInvalidSettings), errors.Is(err, sshkeys.ErrSignatureFlags), errors.Is(err, sshkeys.ErrSnapshotTooLarge):
		// These validators return fixed explanations, never pasted private material.
		status, message = http.StatusBadRequest, err.Error()
	default:
		// Unknown failures are neither echoed nor logged with secret-bearing input.
		a.log().Error("SSH operation failed", "method", r.Method, "path", r.URL.Path)
	}
	auth.WriteJSON(w, status, auth.Problem{Error: message})
}

// sshRegistration reports authentication and signing registration independently.
// Failure is unknown, and is never on the import/update path.
func (a *API) sshRegistration(ctx context.Context, logins []string, keys []sshkeys.Key) map[string]SSHRegistration {
	result := make(map[string]SSHRegistration, len(keys))
	for _, key := range keys {
		result[key.ID] = SSHRegistration{Authentication: "unknown", Signing: "unknown"}
	}
	if len(logins) == 0 || len(keys) == 0 {
		return result
	}
	instance, err := a.githubInstance()
	if err != nil {
		return result
	}
	g := a.githubScoped(credentialScope{kind: "anonymous", instance: instance})
	for _, kind := range []string{"keys", "ssh_signing_keys"} {
		registered := map[string]bool{}
		complete := true
		paused := false
		for _, login := range logins {
			// Anonymous pacing applies to the entire registration sweep, not just
			// one login or key kind. Unread registration remains unknown.
			if a.githubPaused(g.scope) {
				complete, paused = false, true
				break
			}
			accountKeys, err := g.publicSSHKeys(ctx, login, kind)
			if err != nil {
				var limited *githubRateLimit
				if errors.As(err, &limited) {
					complete, paused = false, true
					break
				}
				// GitHub unavailability is an explicit unknown registration fact.
				a.log().Debug("SSH registration lookup unavailable", "kind", kind)
				complete = false
				continue
			}
			for key := range accountKeys {
				registered[key] = true
			}
		}
		for _, key := range keys {
			public, err := sshkeys.PublicKey(key.PublicKey)
			if err != nil {
				continue
			} // Store validation normally precludes corrupt public metadata.
			status := "unknown"
			if complete {
				status = "not-registered"
			}
			if registered[string(public.Marshal())] {
				status = "registered"
			}
			entry := result[key.ID]
			if kind == "keys" {
				entry.Authentication = status
			} else {
				entry.Signing = status
			}
			result[key.ID] = entry
		}
		if paused {
			return result
		}
	}
	return result
}

const maxSSHRegistrationPages = 100

// publicSSHKeys uses public-account endpoints, with no token and no added scope.
// Pages are numbered locally rather than following an untrusted Link URL.
func (g github) publicSSHKeys(ctx context.Context, login, kind string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, githubTimeout)
	defer cancel()
	keys := map[string]bool{}
	remaining := int64(githubMaxBytes)
	for page := 1; page <= maxSSHRegistrationPages; page++ {
		path := fmt.Sprintf("/users/%s/%s?per_page=%d&page=%d", url.PathEscape(login), kind, perPage, page)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base()+path, nil)
		if err != nil {
			return nil, fmt.Errorf("make SSH registration request: %w", err)
		}
		request.Header.Set("Accept", "application/vnd.github+json")
		request.Header.Set("User-Agent", "distributed-hub")
		request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		response, err := g.request(request)
		if err != nil {
			return nil, fmt.Errorf("read SSH registration: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, remaining+1))
		closeErr := response.Body.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return nil, fmt.Errorf("read SSH registration body: %w", err)
		}
		if err := g.currentScope(ctx); err != nil {
			return nil, err
		}
		if err := g.observe(response.Header, response.StatusCode, raw, githubCore); err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK || int64(len(raw)) > remaining {
			return nil, errors.New("SSH registration unavailable or too large")
		}
		remaining -= int64(len(raw))
		var entries []struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return nil, errors.New("invalid SSH registration response")
		}
		for _, entry := range entries {
			public, _, _, _, err := ssh.ParseAuthorizedKey([]byte(entry.Key))
			if err != nil {
				return nil, errors.New("invalid SSH registration key")
			}
			keys[string(public.Marshal())] = true
		}
		if len(entries) < perPage {
			return keys, nil
		}
	}
	return nil, errors.New("SSH registration page limit exceeded")
}
