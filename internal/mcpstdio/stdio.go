// Package mcpstdio serves the tools-only MCP protocol over newline-delimited JSON.
package mcpstdio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// ErrInvalidCall marks a tool name or arguments rejected by the caller's schema.
// These failures are JSON-RPC errors rather than tool execution failures.
var ErrInvalidCall = errors.New("invalid tool call")

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Server supplies tool behavior while Serve owns framing and protocol dispatch.
// Callbacks return complete MCP result objects; tool errors become text content.
// All fields are required. LogError also receives nil on successful tool calls.
type Server struct {
	MaxRequestBytes int
	ListTools       func(context.Context) (json.RawMessage, error)
	CallTool        func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	LogError        func(string, error)
	// ConcurrentCalls lets long calls receive notifications/cancelled while held.
	// The short-lived Claude glue retains its synchronous callback contract.
	// CallTool and LogError must support concurrent use when this is enabled.
	ConcurrentCalls bool
}

// Serve reads one JSON object per line and writes only JSON-RPC responses.
func (s Server) Serve(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, s.MaxRequestBytes), s.MaxRequestBytes)
	encoder := json.NewEncoder(stdout)
	var outputMu, activeMu sync.Mutex
	var workers sync.WaitGroup
	active := map[string]context.CancelFunc{}
	writeErrors := make(chan error, 1)
	defer func() {
		activeMu.Lock()
		for _, cancel := range active {
			cancel()
		}
		activeMu.Unlock()
		workers.Wait()
	}()
	initialized := false
	for scanner.Scan() {
		var request struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		response := struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  json.RawMessage `json:"result,omitempty"`
			Error   *rpcError       `json:"error,omitempty"`
		}{JSONRPC: "2.0", ID: json.RawMessage("null")}
		toolFailureLogged := false
		err := json.Unmarshal(scanner.Bytes(), &request)
		switch {
		case err != nil:
			s.LogError("mcp.parse", err)
			toolFailureLogged = true
			response.Error = &rpcError{-32700, "Parse error"}
		case request.JSONRPC != "2.0" || request.Method == "":
			// Caller validation: only JSON-RPC 2.0 method requests are supported.
			response.Error = &rpcError{-32600, "Invalid request"}
		case len(request.ID) == 0:
			if s.ConcurrentCalls && request.Method == "notifications/cancelled" {
				var cancellation struct {
					RequestID json.RawMessage `json:"requestId"`
				}
				if json.Unmarshal(request.Params, &cancellation) == nil {
					activeMu.Lock()
					if cancel := active[string(cancellation.RequestID)]; cancel != nil {
						cancel()
					}
					activeMu.Unlock()
				}
			}
			// Notifications have no JSON-RPC reply.
			continue
		case request.ID[0] != '"' && request.ID[0] != '-' && (request.ID[0] < '0' || request.ID[0] > '9'):
			// The JSON-RPC caller must identify requests with a string or number.
			response.Error = &rpcError{-32600, "Request id must be a string or number"}
		default:
			response.ID = request.ID
			switch request.Method {
			case "initialize":
				initialized = true
				response.Result = json.RawMessage(`{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"distributed","version":"1"}}`)
			case "ping":
				response.Result = json.RawMessage(`{}`)
			case "tools/list", "tools/call":
				// The caller must complete the MCP handshake before using tools.
				if !initialized {
					response.Error = &rpcError{-32600, "Initialize before using tools"}
					break
				}
				if request.Method == "tools/list" {
					result, err := s.ListTools(ctx)
					if err != nil {
						// A failed listing cannot be presented as an empty tool catalog.
						s.LogError("mcp.tools/list", err)
						toolFailureLogged = true
						response.Error = &rpcError{-32603, err.Error()}
					} else {
						response.Result = result
					}
					break
				}
				var call struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
					Meta      json.RawMessage `json:"_meta,omitempty"`
				}
				decoder := json.NewDecoder(bytes.NewReader(request.Params))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&call); err != nil {
					// Caller validation: reject params outside the tools/call shape.
					s.LogError("mcp.tools/call", err)
					toolFailureLogged = true
					response.Error = &rpcError{-32602, "Expected a tool name and its arguments"}
					break
				}
				if s.ConcurrentCalls {
					id := string(request.ID)
					activeMu.Lock()
					if active[id] != nil { // Caller validation: a pending request must have a unique ID.
						activeMu.Unlock()
						response.Error = &rpcError{-32600, "Request id is already pending"}
						break
					}
					callCtx, cancel := context.WithCancel(ctx)
					active[id] = cancel
					activeMu.Unlock()
					workers.Add(1)
					go func() {
						defer workers.Done()
						defer cancel()
						defer func() { activeMu.Lock(); delete(active, id); activeMu.Unlock() }()
						response.Result, response.Error = s.call(callCtx, call.Name, call.Arguments)
						outputMu.Lock()
						err := encoder.Encode(response)
						outputMu.Unlock()
						if err != nil {
							select {
							case writeErrors <- err:
							default:
							}
						}
					}()
					continue
				}
				response.Result, response.Error = s.call(ctx, call.Name, call.Arguments)
				toolFailureLogged = true
			default:
				response.Error = &rpcError{-32601, "Method not found"}
			}
		}
		if response.Error != nil && !toolFailureLogged {
			s.LogError("mcp."+request.Method, errors.New(response.Error.Message))
		}
		outputMu.Lock()
		err = encoder.Encode(response)
		outputMu.Unlock()
		if err != nil {
			return fmt.Errorf("mcp: write response: %w", err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("mcp: read request: %w", err)
	}
	// EOF ends the stdio transport: held approvals must not survive the client.
	activeMu.Lock()
	for _, cancel := range active {
		cancel()
	}
	activeMu.Unlock()
	workers.Wait()
	select {
	case err := <-writeErrors:
		return fmt.Errorf("mcp: write response: %w", err)
	default:
	}
	return nil
}

func (s Server) call(ctx context.Context, name string, arguments json.RawMessage) (json.RawMessage, *rpcError) {
	result, err := s.CallTool(ctx, name, arguments)
	s.LogError("mcp.tools/call."+name, err)
	if errors.Is(err, ErrInvalidCall) { // Caller validation failures use JSON-RPC's invalid-params code.
		return nil, &rpcError{-32602, err.Error()}
	}
	if err != nil {
		return TextResult(err.Error(), true), nil
	}
	return result, nil
}

// TextResult builds an MCP result containing a single text item.
func TextResult(text string, isError bool) json.RawMessage {
	result := struct {
		Content []textContent `json:"content"`
		IsError bool          `json:"isError,omitempty"`
	}{Content: []textContent{{"text", text}}, IsError: isError}
	encoded, _ := json.Marshal(result)
	return encoded
}
