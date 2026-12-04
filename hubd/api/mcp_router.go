package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// mcpResponseLimit bounds tool answers and every handler error.
const mcpResponseLimit = 1 << 20

type mcpCallRequest struct {
	TopicID   string          `json:"topicId"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type mcpText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpResult struct {
	Content []mcpText `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// mcpCaller validates the node identity supplied by the tunnel, not by the guest.
// The topic is the caller.
func (a *API) mcpCaller(ctx context.Context, topicID string) (store.Topic, error) {
	nodeID, reporting := nodes.Reporting(ctx)
	// Caller validation: an MCP request must arrive over its node's tunnel.
	if !reporting {
		return store.Topic{}, errors.New("MCP calls require a node tunnel")
	}
	topic, found, err := a.Store.FindTopic(ctx, topicID)
	if err != nil {
		return store.Topic{}, fmt.Errorf("read MCP calling topic: %w", err)
	}
	// Caller validation: a node cannot claim another node's topic or a host caller.
	if !found || topic.NodeID != nodeID {
		return store.Topic{}, errors.New("MCP caller must be a sandboxed topic on the reporting node")
	}
	settings, err := a.Store.MCPSettings(ctx, topicID)
	if err != nil {
		return store.Topic{}, fmt.Errorf("read calling topic MCP settings: %w", err)
	}
	// Caller validation: disabling MCP revokes existing guest credentials at hubd.
	if !settings.Enabled {
		return store.Topic{}, errors.New("distributed MCP server is disabled for this topic")
	}
	return topic, nil
}

func (a *API) mcpEffectiveLevel(ctx context.Context, topicID string, tool mcp.Tool, targetTopic string) (string, error) {
	hub, err := a.Store.MCPHubOverrides(ctx)
	if err != nil {
		return "", fmt.Errorf("read hub MCP permissions: %w", err)
	}
	topic, err := a.Store.MCPTopicOverrides(ctx, topicID)
	if err != nil {
		return "", fmt.Errorf("read topic MCP permissions: %w", err)
	}
	level := tool.DefaultLevel
	if override, changed := hub[tool.Name]; changed {
		level = override
	}
	if override, changed := topic[tool.Name]; changed {
		level = override
	}
	return level, nil
}

func (a *API) listMCPTools(w http.ResponseWriter, r *http.Request) {
	topicID := r.URL.Query().Get("topicId")
	if _, err := a.mcpCaller(r.Context(), topicID); err != nil {
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: err.Error()})
		return
	}
	catalog, err := mcpCatalog()
	if err != nil {
		a.fail(w, r, "could not load the MCP catalog", err)
		return
	}
	tools := make([]mcp.Tool, 0, len(catalog))
	for _, tool := range catalog {
		level, err := a.mcpEffectiveLevel(r.Context(), topicID, tool, topicID)
		if err != nil {
			a.fail(w, r, "could not read MCP tool permissions", err)
			return
		}
		if level == "blocked" {
			continue
		}
		if level == "approval" {
			tool.Description += " Requires approval in the distributed-sbx hub."
		}
		tools = append(tools, tool)
	}
	auth.WriteJSON(w, http.StatusOK, struct {
		Tools []mcp.Tool `json:"tools"`
	}{Tools: tools})
}

func (a *API) callMCPTool(w http.ResponseWriter, r *http.Request) {
	var call mcpCallRequest
	if !read(w, r, &call) {
		return
	}
	level, outcome := "", "refused"
	defer func() {
		a.log().Info("MCP call", "topic", call.TopicID,
			"tool", call.Name, "level", level, "outcome", outcome)
	}()
	answer := func(err error) {
		auth.WriteJSON(w, http.StatusOK, mcpResult{
			Content: []mcpText{{Type: "text", Text: err.Error()}}, IsError: true,
		})
	}
	if _, err := a.mcpCaller(r.Context(), call.TopicID); err != nil {
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: err.Error()})
		return
	}
	catalog, err := mcpCatalog()
	if err != nil {
		answer(err)
		return
	}
	var selected *mcp.Tool
	for i := range catalog {
		if catalog[i].Name == call.Name {
			selected = &catalog[i]
			break
		}
	}
	// Caller validation: the guest cannot choose arbitrary operator routes.
	if selected == nil {
		answer(fmt.Errorf("unknown MCP tool %q", call.Name))
		return
	}
	level, err = a.mcpEffectiveLevel(r.Context(), call.TopicID, *selected, "")
	if err != nil {
		answer(err)
		return
	}
	// Caller validation: blocked tools are refused even with incomplete arguments.
	if level == "blocked" {
		answer(fmt.Errorf("MCP tool %q is blocked", call.Name))
		return
	}
	request, err := selected.Request(r.Context(), call.Arguments, call.TopicID)
	if err != nil {
		answer(err)
		return
	}
	targetTopic := mcpRequestTopic(request)
	level, err = a.mcpEffectiveLevel(r.Context(), call.TopicID, *selected, targetTopic)
	if err != nil {
		answer(err)
		return
	}
	if level == "blocked" {
		answer(fmt.Errorf("MCP tool %q is blocked", call.Name))
		return
	}
	if level == "approval" {
		arguments, err := mcpApprovalArguments(*selected, call.Arguments)
		// Caller validation: a failed safe projection must never expose raw arguments.
		if err != nil {
			answer(errors.New("could not prepare MCP approval arguments"))
			return
		}
		target, err := a.mcpApprovalTarget(r.Context(), request)
		if err != nil {
			answer(err)
			return
		}
		if err := a.awaitMCPApproval(r.Context(), mcpApproval{
			TopicID: call.TopicID, Tool: call.Name, Arguments: arguments,
			Target: target,
		}); err != nil {
			answer(err)
			return
		}
	}
	// Caller validation: a held approval cannot outlive revocation or cancellation.
	if err := r.Context().Err(); err != nil {
		answer(err)
		return
	}
	if _, err := a.mcpCaller(r.Context(), call.TopicID); err != nil {
		answer(err)
		return
	}
	current, err := a.mcpEffectiveLevel(r.Context(), call.TopicID, *selected, targetTopic)
	if err != nil {
		answer(err)
		return
	}
	if current == "blocked" {
		answer(fmt.Errorf("MCP tool %q is blocked", call.Name))
		return
	}
	response := &mcpResponse{header: make(http.Header)}
	a.fleetWakeAfter(a.OperatorHandler()).ServeHTTP(response, request)
	text, err := response.text()
	if err != nil {
		outcome = "error"
		answer(err)
		return
	}
	outcome = "success"
	auth.WriteJSON(w, http.StatusOK, mcpResult{Content: []mcpText{{Type: "text", Text: text}}})
}

// mcpApprovalArguments projects only the review data. The bound HTTP request
// retains its original body while the call waits for the operator.
func mcpApprovalArguments(tool mcp.Tool, arguments json.RawMessage) (json.RawMessage, error) {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &values); err != nil {
		return nil, fmt.Errorf("decode MCP approval arguments: %w", err)
	}
	// Caller validation: only flat argument objects can be safely projected.
	if values == nil {
		return nil, errors.New("arguments must be an object")
	}
	if body := tool.Binding.Body; body != nil {
		// Catalog validation: bound bodies must match the named object schema.
		if body.Kind() != reflect.Struct {
			return nil, errors.New("approval request body must be a struct")
		}
		for i := range body.NumField() {
			field := body.Field(i)
			if field.Tag.Get("mcp") != "secret" {
				continue
			}
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if name == "" {
				name = field.Name
			}
			// Catalog validation: secret declarations must name a JSON argument.
			if !field.IsExported() || field.Anonymous || name == "-" {
				return nil, errors.New("secret field must be a named JSON argument")
			}
			if _, present := values[name]; present {
				values[name] = json.RawMessage(`"[redacted]"`)
			}
		}
	}
	projected, err := json.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("encode MCP approval arguments: %w", err)
	}
	return projected, nil
}

func mcpRequestTopic(r *http.Request) string {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) >= 3 && parts[0] == "api" && parts[1] == "topics" {
		return parts[2]
	}
	return ""
}

func (a *API) mcpApprovalTarget(ctx context.Context, request *http.Request) (*mcpApprovalTarget, error) {
	target := &mcpApprovalTarget{TopicID: mcpRequestTopic(request)}
	parts := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
	if len(parts) >= 3 && parts[1] == "nodes" {
		target.NodeID = parts[2]
	}
	if request.GetBody != nil {
		body, err := request.GetBody()
		if err != nil {
			return nil, fmt.Errorf("copy MCP target arguments: %w", err)
		}
		var destination struct {
			TopicID string `json:"topicId"`
			NodeID  string `json:"nodeId"`
		}
		decodeErr := json.NewDecoder(body).Decode(&destination)
		if err := errors.Join(decodeErr, body.Close()); err != nil {
			return nil, fmt.Errorf("read MCP approval destination: %w", err)
		}
		if destination.TopicID != "" {
			target.TopicID = destination.TopicID
		}
		if destination.NodeID != "" {
			target.NodeID = destination.NodeID
		}
	}
	if target.TopicID != "" {
		topic, found, err := a.Store.FindTopic(ctx, target.TopicID)
		if err != nil {
			return nil, fmt.Errorf("read MCP target topic: %w", err)
		}
		if found {
			target.NodeID = topic.NodeID
		}
	}
	return target, nil
}

// mcpResponse caps writes while the real handler runs.
type mcpResponse struct {
	header http.Header
	status int
	body   []byte
	err    error
}

func (r *mcpResponse) Header() http.Header { return r.header }

func (r *mcpResponse) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *mcpResponse) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	// Caller validation: return no partial answer when a handler exceeds the cap.
	if len(data) > mcpResponseLimit-len(r.body) {
		r.err = fmt.Errorf("MCP response exceeds the %d-byte limit", mcpResponseLimit)
		return 0, r.err
	}
	if r.err != nil {
		return 0, r.err
	}
	r.body = append(r.body, data...)
	return len(data), nil
}

func (r *mcpResponse) text() (string, error) {
	if r.err != nil {
		return "", r.err
	}
	if len(r.body) != 0 {
		contentType, _, err := mime.ParseMediaType(r.header.Get("Content-Type"))
		isJSON := contentType == "application/json" || strings.HasSuffix(contentType, "+json")
		// Caller validation: neither successful nor failed binary/streaming
		// responses can become tool text merely by carrying a Content-Type.
		if err != nil || (!strings.HasPrefix(contentType, "text/") && !isJSON) || contentType == "text/event-stream" || !utf8.Valid(r.body) {
			return "", errors.New("MCP tool returned a non-JSON, non-text response")
		}
		if isJSON && !json.Valid(r.body) {
			return "", errors.New("MCP tool returned invalid JSON")
		}
	}
	if r.status >= http.StatusMultipleChoices {
		var problem auth.Problem
		if json.Unmarshal(r.body, &problem) == nil && problem.Error != "" {
			return "", errors.New(problem.Error)
		}
		return "", fmt.Errorf("hub handler returned HTTP %d: %s", r.status, strings.TrimSpace(string(r.body)))
	}
	return string(r.body), nil
}
