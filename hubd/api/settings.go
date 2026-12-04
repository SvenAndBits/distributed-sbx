package api

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// The hub's settings for sandboxed topics: the SSH collection and the
// per-repository tokens, alongside a read-only view of the account-wide GitHub
// link that lives elsewhere. Every route here answers with status — what is set,
// and what can be said about it — and never with a secret.

// HubSettingsStatus is the hub's settings as the operator sees them: whether
// each secret is set and what can be said about it, never the secret.
type HubSettingsStatus struct {
	Github GithubConnection  `json:"github"`
	SSH    SSHSettingsStatus `json:"ssh"`
	// Registries lists every stored pull credential's host and username —
	// exact hosts, and never a token.
	Registries      []store.RegistryCredentialStatus `json:"registries"`
	SandboxLogLevel protocol.SandboxLogLevel         `json:"sandboxLogLevel"`
	// PreviewCap is the effective whole-file preview limit in bytes.
	PreviewCap int64 `json:"previewCap"`
	// SandboxInstrumentation is whether nodes sample their sandboxes.
	SandboxInstrumentation bool `json:"sandboxInstrumentation"`
	// Launch is the terminal launch configuration the hub applies when it
	// opens a terminal.
	Launch store.LaunchSettings `json:"launch"`
	Relay  RelaySettingsStatus  `json:"relay"`
}

type RelaySettingsStatus struct {
	Enabled     bool `json:"enabled"`
	RewriteHost bool `json:"rewriteHost"`
	// Origin is the configured relay's scheme and authority; empty when Relay
	// is not configured.
	Origin string `json:"origin,omitempty"`
}

// relayStatus is the Relay part of the settings, with the stored Host header default.
func (a *API) relayStatus(rewriteHost bool) RelaySettingsStatus {
	status := RelaySettingsStatus{Enabled: a.relayEnabled(), RewriteHost: rewriteHost}
	if status.Enabled {
		status.Origin = a.Relay.Config.Origin()
	}
	return status
}

// relayEnabled is whether this deployment has somewhere to serve an origin of
// its own. It is what `GET /api/settings` reports as `relay.enabled`.
func (a *API) relayEnabled() bool { return a.Relay != nil && a.Relay.Config.Host != "" }

type setRelaySettingsRequest struct {
	RewriteHost *bool `json:"rewriteHost"`
}

// setRelaySettings changes the default for subsequent lease requests, not active
// leases. Relay availability is deployment configuration, not a stored setting.
func (a *API) setRelaySettings(w http.ResponseWriter, r *http.Request) {
	var asked setRelaySettingsRequest
	if !read(w, r, &asked) {
		return
	}
	// The caller must supply a boolean; omission and null are not a reset to off.
	if asked.RewriteHost == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "rewriteHost must be a boolean"})
		return
	}
	if err := a.Store.SetRelayRewriteHost(r.Context(), *asked.RewriteHost); err != nil {
		a.fail(w, r, "could not save relay settings", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, a.relayStatus(*asked.RewriteHost))
}

// GithubConnection is the distinct connected accounts shown in settings.
// Full connection metadata lives under /api/github.
type GithubConnection struct {
	Connected bool     `json:"connected"`
	Logins    []string `json:"logins"`
}

// ProjectCredentialStatus is what the operator sees about a repository's token:
// whether one is stored and, if so, what validating it found. Never the token.
type ProjectCredentialStatus struct {
	Present bool `json:"present"`
	store.ProjectCredentialMeta
}

func (a *API) showSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	links, err := a.Store.GithubLinks(ctx)
	if err != nil {
		a.fail(w, r, "could not read the GitHub link", err)

		return
	}

	sshSnapshot, err := a.Store.SSHSettings(ctx)
	if err != nil {
		a.fail(w, r, "could not read the signing key", err)

		return
	}

	registries, err := a.Store.RegistryCredentialStatuses(ctx)
	if err != nil {
		a.fail(w, r, "could not read the registry credentials", err)

		return
	}

	launch, err := a.Store.Settings(ctx)
	if err != nil {
		a.fail(w, r, "could not read launch settings", err)

		return
	}
	previewCap, err := a.Store.PreviewCap(ctx)
	if err != nil {
		a.fail(w, r, "could not read the preview cap", err)
		return
	}
	sandboxLogLevel, err := a.Store.SandboxLogLevel(ctx)
	if err != nil {
		a.fail(w, r, "could not read the sandbox log level", err)

		return
	}
	sandboxInstrumentation, err := a.Store.SandboxInstrumentation(ctx)
	if err != nil {
		a.fail(w, r, "could not read sandbox instrumentation", err)

		return
	}

	rewriteHost, err := a.Store.RelayRewriteHost(ctx)
	if err != nil {
		a.fail(w, r, "could not read relay settings", err)
		return
	}

	status := HubSettingsStatus{
		Relay:                  a.relayStatus(rewriteHost),
		Github:                 GithubConnection{Logins: []string{}},
		SSH:                    SSHSettingsStatus{Snapshot: sshSnapshot},
		Registries:             registries,
		SandboxLogLevel:        sandboxLogLevel,
		PreviewCap:             previewCap,
		SandboxInstrumentation: sandboxInstrumentation,
		Launch:                 launch,
	}
	seen := map[string]bool{}
	for _, link := range links {
		if link.Present {
			status.Github.Connected = true
			if !seen[strings.ToLower(link.Login)] {
				status.Github.Logins = append(status.Github.Logins, link.Login)
				seen[strings.ToLower(link.Login)] = true
			}
		}
	}
	status.SSH.Registration = a.sshRegistration(ctx, status.Github.Logins, sshSnapshot.Keys)

	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, status)
}

type setSandboxLogLevelRequest struct {
	Level protocol.SandboxLogLevel `json:"level"`
}

type setPreviewCapRequest struct {
	Cap int64 `json:"cap"`
}

// setPreviewCap changes the whole-file preview limit in bytes.
func (a *API) setPreviewCap(w http.ResponseWriter, r *http.Request) {
	var asked setPreviewCapRequest
	if !read(w, r, &asked) {
		return
	}
	if err := a.Store.SetPreviewCap(r.Context(), asked.Cap); err != nil {
		// Caller validation: out-of-range caps, including omitted or null caps,
		// must not replace the current setting.
		if errors.Is(err, store.ErrInvalidPreviewCap) {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Preview cap must be between 1 MiB and 512 MiB"})
			return
		}
		a.fail(w, r, "could not set the preview cap", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, asked)
}

// clearPreviewCap restores the default whole-file preview limit.
func (a *API) clearPreviewCap(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.ClearPreviewCap(r.Context()); err != nil {
		a.fail(w, r, "could not clear the preview cap", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) setSandboxLogLevel(w http.ResponseWriter, r *http.Request) {
	var asked setSandboxLogLevelRequest
	if !read(w, r, &asked) {
		return
	}
	if !asked.Level.Valid() || asked.Level == protocol.SandboxLogOff {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "sandbox logging needs error, warn, info, debug, or trace"})

		return
	}
	if err := a.Store.SetSandboxLogLevel(r.Context(), asked.Level); err != nil {
		a.fail(w, r, "could not set the sandbox log level", err)

		return
	}
	auth.WriteJSON(w, http.StatusOK, struct {
		Level protocol.SandboxLogLevel `json:"level"`
	}{Level: asked.Level})
}

type setSandboxInstrumentationRequest struct {
	Enabled *bool `json:"enabled"`
}

func (a *API) setSandboxInstrumentation(w http.ResponseWriter, r *http.Request) {
	var asked setSandboxInstrumentationRequest
	if !read(w, r, &asked) {
		return
	}
	// Caller validation: a body without the field must not read as off.
	if asked.Enabled == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "enabled is required"})

		return
	}
	if err := a.Store.SetSandboxInstrumentation(r.Context(), *asked.Enabled); err != nil {
		a.fail(w, r, "could not change sandbox instrumentation", err)

		return
	}
	auth.WriteJSON(w, http.StatusOK, struct {
		Enabled bool `json:"enabled"`
	}{Enabled: *asked.Enabled})
}

func (a *API) clearSandboxLogLevel(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.ClearSandboxLogLevel(r.Context()); err != nil {
		a.fail(w, r, "could not turn sandbox logging off", err)

		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// registryHost is the shape a credential's host key may take: a hostname
// with an optional port, lowercase, no scheme and no path — the exact-match
// key nothing widens.
var registryHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]+)?$`)

type setRegistryCredentialRequest struct {
	Username string `json:"username"`
	Token    string `json:"token"`
}

// setRegistryCredential validates authenticated access against exactly the
// named host before it atomically replaces that host's encrypted pair. A
// failed validation leaves an existing credential untouched.
func (a *API) setRegistryCredential(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	if !registryHost.MatchString(host) {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a registry host is a hostname with an optional port — no scheme, no path"})

		return
	}

	if host != vault.DockerHubHost && vault.CanonicalRegistryHost(host) == vault.DockerHubHost {
		// Docker Hub's other names. The credential is keyed by the host an
		// image reference says, and pulls look it up under docker.io — a pair
		// stored under an alias would be a second row for one registry.
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "store Docker Hub credentials under docker.io"})

		return
	}

	var asked setRegistryCredentialRequest
	if !read(w, r, &asked) {
		return
	}

	username := strings.TrimSpace(asked.Username)
	token := strings.TrimSpace(asked.Token)
	if username == "" || token == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a username and personal access token are needed"})

		return
	}

	if err := a.validateRegistryCredential(r.Context(), host, username, token); err != nil {
		a.writeRegistryValidationError(w, r, host, err)

		return
	}

	stored, err := a.Store.SetRegistryCredential(r.Context(), host, username, token)
	if err != nil {
		a.fail(w, r, "could not keep the registry credential", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, stored)
}

func (a *API) clearRegistryCredential(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	if err := a.Store.ClearRegistryCredential(r.Context(), host); err != nil {
		a.fail(w, r, "could not forget the registry credential", err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (a *API) showProjectCredential(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}
	project, err := a.Store.Project(r.Context(), repo)
	if err != nil {
		a.projectConfigError(w, r, err)
		return
	}

	meta, present, err := a.Store.ProjectCredential(r.Context(), repo)
	if err != nil {
		a.fail(w, r, "could not read that token", err)

		return
	}

	// Present or not, the answer names the repository it is about.
	meta.ProjectID = repo
	meta.Repo = project.Namespace

	auth.WriteJSON(w, http.StatusOK, ProjectCredentialStatus{Present: present, ProjectCredentialMeta: meta})
}

type setProjectCredentialRequest struct {
	Token string `json:"token"`
}

// setProjectCredential validates a per-repository token against its repository
// and keeps it. A token GitHub will not have is refused and not stored; one it
// accepts is kept with what it can do, even if that turns out to be less than
// enabling a sandbox needs — the status says so rather than the save failing.
func (a *API) setProjectCredential(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}

	var asked setProjectCredentialRequest
	if !read(w, r, &asked) {
		return
	}

	token := strings.TrimSpace(asked.Token)
	if token == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "a token is needed"})

		return
	}

	project, err := a.Store.Project(r.Context(), repo)
	if err != nil {
		a.projectConfigError(w, r, err)
		return
	}
	capability, err := a.probeProjectCredential(r.Context(), a.gitHub(), token, project)
	if err != nil {
		refuseGithub(w, err)

		return
	}
	if !capability.Valid {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "provider did not accept that token"})

		return
	}

	stored, err := a.Store.SetProjectCredential(r.Context(), token, store.ProjectCredentialMeta{
		ProjectID: repo,
		Login:     capability.Login,
		Last4:     last4(token),
		Kind:      capability.Kind,
		Read:      capability.Read,
		Write:     capability.Write,
		PR:        capability.PR,
		Expiry:    capability.Expiry,
		Valid:     capability.Valid,
	})
	if err != nil {
		a.fail(w, r, "could not keep that token", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, ProjectCredentialStatus{Present: true, ProjectCredentialMeta: stored})
}

func (a *API) clearProjectCredential(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}

	if err := a.Store.ClearProjectCredential(r.Context(), repo); err != nil {
		a.fail(w, r, "could not forget that token", err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// setShells replaces the whole terminal shell list; there is no clear, since
// the list is never absent — a fresh hub already has one.
func (a *API) setShells(w http.ResponseWriter, r *http.Request) {
	var asked protocol.ShellList
	if !read(w, r, &asked) {
		return
	}

	if err := a.Store.SetShellList(r.Context(), asked); err != nil {
		a.refuseSettings(w, r, err)

		return
	}
	auth.WriteJSON(w, http.StatusOK, asked)
}

func (a *API) refuseSettings(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrInvalidLaunchSettings):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	default:
		a.fail(w, r, "could not update launch settings", err)
	}
}
