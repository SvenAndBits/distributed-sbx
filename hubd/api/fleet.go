package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// FleetMachine describes a direct SSH target, without topic permission or secrets.
type FleetMachine struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Aliases      []string `json:"aliases"`
	Description  string   `json:"description"`
	Endpoint     string   `json:"endpoint"`
	Port         int      `json:"port"`
	Account      string   `json:"account"`
	CredentialID string   `json:"credentialId"`
	HostKey      string   `json:"hostKey"`
	NodeIDs      []string `json:"nodeIds"`
	CreatedAt    string   `json:"createdAt"`
}

type FleetInventory struct {
	Revision    uint64         `json:"revision"`
	Credentials []sshkeys.Key  `json:"credentials"`
	Machines    []FleetMachine `json:"machines"`
}

type FleetShare struct {
	MachineID string            `json:"machineId"`
	Policy    store.FleetPolicy `json:"policy"`
}

type TopicFleetShares struct {
	Revision uint64       `json:"revision"`
	Shares   []FleetShare `json:"shares"`
}

func fleetInventory(snapshot store.FleetSnapshot) FleetInventory {
	view := FleetInventory{Revision: snapshot.Revision, Credentials: snapshot.Credentials, Machines: make([]FleetMachine, 0, len(snapshot.Machines))}
	for _, machine := range snapshot.Machines {
		view.Machines = append(view.Machines, FleetMachine{
			ID: machine.ID, Name: machine.Name, Endpoint: machine.Endpoint, Port: machine.Port,
			Aliases: machine.Aliases, Description: machine.Description,
			Account: machine.Account, CredentialID: machine.CredentialID, HostKey: machine.HostKey,
			NodeIDs: machine.NodeIDs, CreatedAt: machine.CreatedAt,
		})
	}
	return view
}

// showFleet reads public inventory without contacting target machines or nodes.
func (a *API) showFleet(w http.ResponseWriter, r *http.Request) {
	snapshot, err := a.Store.FleetInventory(r.Context())
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, fleetInventory(snapshot))
}

type importFleetCredentialRequest struct {
	Revision   *uint64 `json:"revision"`
	Label      string  `json:"label"`
	PrivateKey string  `json:"privateKey"`
	Passphrase string  `json:"passphrase"`
}

// importFleetCredential stores a write-only key using the hub's secret encryption.
func (a *API) importFleetCredential(w http.ResponseWriter, r *http.Request) {
	var request importFleetCredentialRequest
	if !readSSH(w, r, &request, sshImportBodyLimit) || !fleetRevision(w, request.Revision) {
		return
	}
	snapshot, err := a.Store.ImportFleetCredential(r.Context(), *request.Revision, request.Label, []byte(request.PrivateKey), []byte(request.Passphrase))
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleetInventory(snapshot))
}

type generateFleetCredentialRequest struct {
	Revision *uint64 `json:"revision"`
	Label    string  `json:"label"`
}

// generateFleetCredential creates a write-only Ed25519 key encrypted by hubd.
func (a *API) generateFleetCredential(w http.ResponseWriter, r *http.Request) {
	var request generateFleetCredentialRequest
	if !readSSH(w, r, &request, maxBody) || !fleetRevision(w, request.Revision) {
		return
	}
	snapshot, err := a.Store.GenerateFleetCredential(r.Context(), *request.Revision, request.Label)
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleetInventory(snapshot))
}

type deleteFleetCredentialRequest struct {
	Revision *uint64 `json:"revision"`
}

type renameFleetCredentialRequest struct {
	Revision *uint64 `json:"revision"`
	Label    string  `json:"label"`
}

// renameFleetCredential updates the label without changing identity or access state.
func (a *API) renameFleetCredential(w http.ResponseWriter, r *http.Request) {
	var request renameFleetCredentialRequest
	if !readSSH(w, r, &request, maxBody) || !fleetRevision(w, request.Revision) {
		return
	}
	snapshot, err := a.Store.RenameFleetCredential(r.Context(), *request.Revision, r.PathValue("credentialId"), request.Label)
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleetInventory(snapshot))
}

func (a *API) deleteFleetCredential(w http.ResponseWriter, r *http.Request) {
	var request deleteFleetCredentialRequest
	if !readSSH(w, r, &request, maxBody) || !fleetRevision(w, request.Revision) {
		return
	}
	snapshot, err := a.Store.DeleteFleetCredential(r.Context(), *request.Revision, r.PathValue("credentialId"))
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleetInventory(snapshot))
}

type saveFleetMachineRequest struct {
	Revision *uint64 `json:"revision"`
	Machine  *struct {
		Name         string   `json:"name"`
		Aliases      []string `json:"aliases"`
		Description  string   `json:"description"`
		Endpoint     string   `json:"endpoint"`
		Port         int      `json:"port"`
		Account      string   `json:"account"`
		CredentialID string   `json:"credentialId"`
		HostKey      string   `json:"hostKey"`
		NodeIDs      []string `json:"nodeIds"`
	} `json:"machine"`
}

// saveFleetMachine replaces machine configuration; non-label edits cancel approval state.
// Access policy is deliberately absent: it belongs to a topic's share.
func (a *API) saveFleetMachine(w http.ResponseWriter, r *http.Request) {
	var request saveFleetMachineRequest
	if !readSSH(w, r, &request, maxBody) || !fleetRevision(w, request.Revision) {
		return
	}
	// Caller validation: no implicit default machine is created from missing data.
	if request.Machine == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Fleet changes require a machine"})
		return
	}
	machine := request.Machine
	settings := store.FleetMachineSettings{Name: strings.TrimSpace(machine.Name), Aliases: machine.Aliases, Description: machine.Description, Endpoint: strings.TrimSpace(machine.Endpoint), Port: machine.Port, Account: machine.Account, CredentialID: machine.CredentialID, HostKey: machine.HostKey, NodeIDs: machine.NodeIDs}
	// Caller validation: reject invalid public fields before entering persistence.
	if err := store.ValidateFleetMachine(&settings); err != nil {
		// Caller validation: label collisions are definitive conflicts, not server failures.
		if errors.Is(err, store.ErrFleetAliasCollision) {
			a.fleetFailure(w, r, err)
			return
		}
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	snapshot, err := a.Store.SaveFleetMachine(r.Context(), *request.Revision, r.PathValue("machineId"), settings)
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleetInventory(snapshot))
}

type deleteFleetMachineRequest struct {
	Revision *uint64 `json:"revision"`
}

type labelFleetMachineRequest struct {
	Revision    *uint64   `json:"revision"`
	Aliases     *[]string `json:"aliases"`
	Description *string   `json:"description"`
}

// labelFleetMachine replaces labels only and returns no inventory or SSH configuration.
func (a *API) labelFleetMachine(w http.ResponseWriter, r *http.Request) {
	var request labelFleetMachineRequest
	if !readSSH(w, r, &request, maxBody) || !fleetRevision(w, request.Revision) {
		return
	}
	// Caller validation: both label fields must be explicit, including when clearing them.
	if request.Aliases == nil || request.Description == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Fleet label changes require aliases and description"})
		return
	}
	revision, err := a.Store.LabelFleetMachine(r.Context(), *request.Revision, r.PathValue("machineId"), *request.Aliases, *request.Description)
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, struct {
		Revision uint64 `json:"revision"`
	}{Revision: revision})
}

func (a *API) deleteFleetMachine(w http.ResponseWriter, r *http.Request) {
	var request deleteFleetMachineRequest
	if !readSSH(w, r, &request, maxBody) || !fleetRevision(w, request.Revision) {
		return
	}
	snapshot, err := a.Store.DeleteFleetMachine(r.Context(), *request.Revision, r.PathValue("machineId"))
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleetInventory(snapshot))
}

func (a *API) showTopicFleet(w http.ResponseWriter, r *http.Request) {
	revision, shares, err := a.Store.TopicFleetShares(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	view := TopicFleetShares{Revision: revision, Shares: make([]FleetShare, 0, len(shares))}
	for _, share := range shares {
		view.Shares = append(view.Shares, FleetShare{MachineID: share.MachineID, Policy: share.Policy})
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, view)
}

type shareFleetMachineRequest struct {
	Revision *uint64           `json:"revision"`
	Policy   store.FleetPolicy `json:"policy"`
}

func (a *API) shareFleetMachine(w http.ResponseWriter, r *http.Request) {
	var request shareFleetMachineRequest
	if !readSSH(w, r, &request, maxBody) || !fleetRevision(w, request.Revision) {
		return
	}
	// Caller validation: absent or unknown policy must not silently grant a share.
	if request.Policy != store.FleetDeny && request.Policy != store.FleetApproval && request.Policy != store.FleetAllow {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Fleet share policy must be deny, approval or allow"})
		return
	}
	if _, err := a.Store.SetTopicFleetShare(r.Context(), *request.Revision, r.PathValue("topicId"), r.PathValue("machineId"), request.Policy); err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	a.showTopicFleet(w, r)
}

func fleetRevision(w http.ResponseWriter, revision *uint64) bool {
	// Caller validation: mutations use optimistic concurrency, never an implicit revision.
	if revision == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Fleet changes require a revision"})
		return false
	}
	return true
}

func (a *API) fleetFailure(w http.ResponseWriter, r *http.Request, err error) {
	status, message := http.StatusInternalServerError, "Fleet operation failed"
	conflict := ""
	switch {
	case errors.Is(err, store.ErrFleetDenied), errors.Is(err, store.ErrSSHBinding):
		status, message = http.StatusForbidden, "Fleet signing access is denied"
	case errors.Is(err, store.ErrFleetRequestGone):
		status, message = http.StatusConflict, store.ErrFleetRequestGone.Error()
	case errors.Is(err, store.ErrNoLifecycle), errors.Is(err, store.ErrSSHStateMissing):
		status, message = http.StatusConflict, "Fleet requires the topic's current execution state"
	case errors.Is(err, sshkeys.ErrFleetSessionBind), errors.Is(err, sshkeys.ErrFleetUserAuth):
		status, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, store.ErrStaleRevision):
		status, message = http.StatusConflict, "Fleet changed; refresh before saving"
		conflict = "revision"
	case errors.Is(err, store.ErrFleetDuplicate), errors.Is(err, store.ErrFleetCredentialUsed), errors.Is(err, store.ErrFleetAliasCollision):
		status, message = http.StatusConflict, err.Error()
	case errors.Is(err, store.ErrFleetNotFound):
		status, message = http.StatusNotFound, "Fleet machine, credential, node or topic does not exist"
	case errors.Is(err, store.ErrFleetTopicAccess):
		status, message = http.StatusForbidden, "Fleet access requires the topic's eligible node"
	case errors.Is(err, store.ErrFleetSelection), errors.Is(err, store.ErrFleetLabelsInvalid):
		status, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, store.ErrSecretsUnavailable):
		status, message = http.StatusServiceUnavailable, store.ErrSecretsUnavailable.Error()
	case errors.Is(err, sshkeys.ErrInvalidKey), errors.Is(err, sshkeys.ErrUnsupportedKey), errors.Is(err, sshkeys.ErrPassphrase), errors.Is(err, sshkeys.ErrInvalidSettings):
		status, message = http.StatusBadRequest, err.Error()
	default:
		// Unknown persistence/encryption failures must not echo private request material.
		a.log().Error("Fleet operation failed", "method", r.Method, "path", r.URL.Path)
	}
	auth.WriteJSON(w, status, struct {
		Error    string `json:"error"`
		Conflict string `json:"conflict,omitempty"`
	}{Error: message, Conflict: conflict})
}
