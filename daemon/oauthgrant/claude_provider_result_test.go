//go:build (darwin || linux) && claude_native_refresh_proof

package oauthgrant

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

// Fields/enums are from the reviewed 2.1.319 SDK schema: ia (assistant
// error), n1/r1 (result), and uR/xv (terminal_reason). Never decode or print the
// result text, assistant content, errors array, account or session identifiers.
type providerHostEvent struct {
	Type           string `json:"type"`
	Subtype        string `json:"subtype"`
	IsError        bool   `json:"is_error"`
	Error          string `json:"error"`
	TerminalReason string `json:"terminal_reason"`
}

type providerHostResult struct {
	success                                      bool
	eventType, subtype, category, terminalReason string
	isError                                      bool
}

func (r providerHostResult) diagnostic() string {
	return fmt.Sprintf("type=%s subtype=%s is_error=%t last_assistant_error=%s terminal_reason=%s", r.eventType, r.subtype, r.isError, r.category, r.terminalReason)
}

func scanProviderHostResults(ctx context.Context, output io.Reader, results chan<- providerHostResult) {
	send := func(result providerHostResult) bool {
		select {
		case results <- result:
			return true
		case <-ctx.Done():
			return false
		}
	}
	category := "not_reported"
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var event providerHostEvent
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			send(providerHostResult{eventType: "invalid_stream", subtype: "invalid_event", isError: true, category: category, terminalReason: "not_reported"})
			return
		}
		if event.Type == "assistant" && event.Error != "" {
			category = providerHostErrorCategory(event.Error)
		}
		if event.Type == "result" {
			result := providerHostResult{success: !event.IsError && event.Subtype == "success", eventType: "result", subtype: providerHostResultSubtype(event.Subtype), isError: event.IsError, category: category, terminalReason: providerHostTerminalReason(event.TerminalReason)}
			if !send(result) {
				return
			}
			category = "not_reported" // SDK emits one result after each turn's assistant frames.
		}
	}
	if scanner.Err() != nil {
		send(providerHostResult{eventType: "invalid_stream", subtype: "stream_read_failed", isError: true, category: category, terminalReason: "not_reported"})
	}
}

func providerHostErrorCategory(value string) string {
	switch value {
	case "authentication_failed", "oauth_org_not_allowed", "account_on_hold", "verification_required", "billing_error", "rate_limit", "overloaded", "invalid_request", "model_not_found", "server_error", "unknown", "max_output_tokens", "cloud_credential_error":
		return value
	default:
		return "other"
	}
}

func providerHostResultSubtype(value string) string {
	switch value {
	case "success", "error_during_execution", "error_max_turns", "error_max_budget_usd", "error_max_structured_output_retries":
		return value
	default:
		return "other"
	}
}

func providerHostTerminalReason(value string) string {
	switch value {
	case "":
		return "not_reported"
	case "blocking_limit", "rapid_refill_breaker", "prompt_too_long", "image_error", "model_error", "api_error", "malformed_tool_use_exhausted", "aborted_streaming", "aborted_tools", "stop_hook_prevented", "hook_stopped", "tool_deferred", "max_turns", "background_requested", "completed", "budget_exhausted", "structured_output_retry_exhausted", "tool_deferred_unavailable", "turn_setup_failed":
		return value
	default:
		return "other"
	}
}

func TestProviderHostResultDiagnostics(t *testing.T) {
	input := `{"type":"assistant","error":"authentication_failed","message":{"content":[{"text":"unlogged private details"}]}}
{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","errors":["unlogged private details"]}
{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed"}
`
	results := make(chan providerHostResult, 2)
	scanProviderHostResults(t.Context(), strings.NewReader(input), results)
	failed, recovered := <-results, <-results
	if failed.success || failed.category != "authentication_failed" || failed.subtype != "success" || !failed.isError || failed.terminalReason != "api_error" {
		t.Fatal("structured API failure classification was lost")
	}
	if !recovered.success || recovered.category != "not_reported" {
		t.Fatal("previous turn's error category leaked into the next result")
	}
	if strings.Contains(failed.diagnostic(), "private") {
		t.Fatal("diagnostic included unstructured CLI output")
	}
}

func TestProviderHostResultDiagnosticsRedactUnknownValues(t *testing.T) {
	const secret = "secret-marker-never-log"
	input := `{"type":"assistant","error":"` + secret + `"}
{"type":"result","subtype":"` + secret + `","is_error":true,"terminal_reason":"` + secret + `","errors":["` + secret + `"],"result":"` + secret + `"}
`
	results := make(chan providerHostResult, 1)
	scanProviderHostResults(t.Context(), strings.NewReader(input), results)
	result := <-results
	if result.success || result.subtype != "other" || result.category != "other" || result.terminalReason != "other" || strings.Contains(result.diagnostic(), secret) {
		t.Fatal("unknown CLI values were not safely classified")
	}
}

func TestProviderHostResultCurrentCredentialErrors(t *testing.T) {
	for _, category := range []string{"verification_required", "cloud_credential_error"} {
		t.Run(category, func(t *testing.T) {
			input := `{"type":"assistant","error":"` + category + `","message":{"content":"private"}}
{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error"}
`
			results := make(chan providerHostResult, 1)
			scanProviderHostResults(t.Context(), strings.NewReader(input), results)
			result := <-results
			if result.success || result.category != category || strings.Contains(result.diagnostic(), "private") {
				t.Fatal("current credential error was lost or exposed private content")
			}
		})
	}
}

func TestProviderHostResultDiagnosticsInvalidStream(t *testing.T) {
	results := make(chan providerHostResult, 1)
	scanProviderHostResults(t.Context(), strings.NewReader("unstructured-private-output\n"), results)
	result := <-results
	if result.success || result.eventType != "invalid_stream" || result.subtype != "invalid_event" || strings.Contains(result.diagnostic(), "private") {
		t.Fatal("invalid stream diagnostic exposed raw output or passed")
	}
}
