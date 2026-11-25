package mcpstdio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize"}`

func TestServeDispatch(t *testing.T) {
	ctx := t.Context()
	var calls []string
	var logged []string
	server := Server{
		MaxRequestBytes: 64 << 10,
		ListTools: func(got context.Context) (json.RawMessage, error) {
			if got != ctx {
				t.Fatal("list context changed")
			}
			calls = append(calls, "list")
			return json.RawMessage(`{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`), nil
		},
		CallTool: func(got context.Context, name string, arguments json.RawMessage) (json.RawMessage, error) {
			if got != ctx {
				t.Fatal("call context changed")
			}
			calls = append(calls, name+":"+string(arguments))
			// Include non-text content to verify forwarded MCP results stay intact.
			return json.RawMessage(`{"content":[{"type":"image","data":"aGVsbG8=","mimeType":"image/png"}],"structuredContent":{"ok":true},"isError":true}`), nil
		},
		LogError: func(operation string, err error) {
			if err != nil {
				t.Fatalf("unexpected %s error: %v", operation, err)
			}
			logged = append(logged, operation)
		},
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"method":"ping"}`,
		initialize,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"list","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":-2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hello"},"_meta":{"progressToken":1}}}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":-2}}`,
	}, "\n") + "\n"
	var output bytes.Buffer
	if err := server.Serve(ctx, strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"result":{}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"distributed","version":"1"}}}`,
		`{"jsonrpc":"2.0","id":"list","result":{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}}`,
		`{"jsonrpc":"2.0","id":-2,"result":{"content":[{"type":"image","data":"aGVsbG8=","mimeType":"image/png"}],"structuredContent":{"ok":true},"isError":true}}`,
	}, "\n") + "\n"
	if output.String() != want {
		t.Fatalf("responses:\n%s\nwant:\n%s", &output, want)
	}
	if !reflect.DeepEqual(calls, []string{"list", `echo:{"text":"hello"}`}) {
		t.Fatalf("callbacks: %v", calls)
	}
	if !reflect.DeepEqual(logged, []string{"mcp.tools/call.echo"}) {
		t.Fatalf("logging: %v", logged)
	}
}

func TestServeErrors(t *testing.T) {
	for _, test := range []struct {
		name       string
		request    string
		beforeInit bool
		callback   string
		code       int
		message    string
		operation  string
	}{
		{"parse", `not-json`, false, "", -32700, "Parse error", "mcp.parse"},
		{"version", `{"jsonrpc":"1.0","id":2,"method":"ping"}`, false, "", -32600, "Invalid request", "mcp.ping"},
		{"method missing", `{"jsonrpc":"2.0","id":2}`, false, "", -32600, "Invalid request", "mcp."},
		{"null id", `{"jsonrpc":"2.0","id":null,"method":"ping"}`, false, "", -32600, "Request id must be a string or number", "mcp.ping"},
		{"object id", `{"jsonrpc":"2.0","id":{},"method":"ping"}`, false, "", -32600, "Request id must be a string or number", "mcp.ping"},
		{"uninitialized list", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, true, "", -32600, "Initialize before using tools", "mcp.tools/list"},
		{"uninitialized call", `{"jsonrpc":"2.0","id":2,"method":"tools/call"}`, true, "", -32600, "Initialize before using tools", "mcp.tools/call"},
		{"unknown method", `{"jsonrpc":"2.0","id":2,"method":"other"}`, false, "", -32601, "Method not found", "mcp.other"},
		{"bad params", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":[]}`, false, "", -32602, "Expected a tool name and its arguments", "mcp.tools/call"},
		{"unknown param", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","other":true}}`, false, "", -32602, "Expected a tool name and its arguments", "mcp.tools/call"},
		{"invalid tool", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo"}}`, false, "call", -32602, "invalid tool call: title required", "mcp.tools/call.echo"},
		{"list failure", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, false, "list", -32603, "catalog unavailable", "mcp.tools/list"},
		{"execution failure", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo"}}`, false, "call", 0, "node unavailable", "mcp.tools/call.echo"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var called, logged []string
			server := Server{
				MaxRequestBytes: 64 << 10,
				ListTools: func(context.Context) (json.RawMessage, error) {
					called = append(called, "list")
					return nil, errors.New("catalog unavailable")
				},
				CallTool: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
					called = append(called, "call")
					if test.code == -32602 {
						return nil, fmt.Errorf("%w: title required", ErrInvalidCall)
					}
					return nil, errors.New("node unavailable")
				},
				LogError: func(operation string, err error) {
					if err == nil {
						t.Fatal("expected logged error")
					}
					logged = append(logged, operation)
				},
			}
			input := test.request + "\n"
			if !test.beforeInit {
				input = initialize + "\n" + input
			}
			var output bytes.Buffer
			if err := server.Serve(t.Context(), strings.NewReader(input), &output); err != nil {
				t.Fatal(err)
			}
			decoder := json.NewDecoder(&output)
			if !test.beforeInit {
				var handshake json.RawMessage
				if err := decoder.Decode(&handshake); err != nil {
					t.Fatal(err)
				}
			}
			var response struct {
				Error  *rpcError `json:"error"`
				Result struct {
					Content []textContent `json:"content"`
					IsError bool          `json:"isError"`
				} `json:"result"`
			}
			if err := decoder.Decode(&response); err != nil {
				t.Fatal(err)
			}
			if test.code != 0 {
				if response.Error == nil || *response.Error != (rpcError{test.code, test.message}) {
					t.Fatalf("error: %+v", response.Error)
				}
			} else if response.Error != nil || !response.Result.IsError || !reflect.DeepEqual(response.Result.Content, []textContent{{"text", test.message}}) {
				t.Fatalf("tool failure: %+v", response)
			}
			if !reflect.DeepEqual(logged, []string{test.operation}) {
				t.Fatalf("logged errors: %v", logged)
			}
			if test.callback == "" && len(called) != 0 || test.callback != "" && !reflect.DeepEqual(called, []string{test.callback}) {
				t.Fatalf("callbacks: %v", called)
			}
		})
	}
}

func TestServeIOFailures(t *testing.T) {
	server := Server{MaxRequestBytes: 64 << 10}
	readErr := errors.New("read failed")
	if err := server.Serve(t.Context(), failingReader{readErr}, io.Discard); !errors.Is(err, readErr) || !strings.Contains(err.Error(), "mcp: read request") {
		t.Fatalf("read error: %v", err)
	}
	writeErr := errors.New("write failed")
	if err := server.Serve(t.Context(), strings.NewReader(initialize+"\n"), failingWriter{writeErr}); !errors.Is(err, writeErr) || !strings.Contains(err.Error(), "mcp: write response") {
		t.Fatalf("write error: %v", err)
	}
	if err := server.Serve(t.Context(), strings.NewReader(strings.Repeat("x", server.MaxRequestBytes)), io.Discard); err == nil || !strings.Contains(err.Error(), "mcp: read request: bufio.Scanner: token too long") {
		t.Fatalf("size limit error: %v", err)
	}
}

func TestTextResult(t *testing.T) {
	if got := string(TextResult("hello\n\"world\"", false)); got != `{"content":[{"type":"text","text":"hello\n\"world\""}]}` {
		t.Fatal(got)
	}
}

func TestConcurrentCallReceivesCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	server := Server{
		MaxRequestBytes: 64 << 10,
		ConcurrentCalls: true,
		CallTool: func(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
		LogError: func(string, error) {},
	}
	in, writer := io.Pipe()
	defer func() { _ = in.Close() }()
	defer func() { _ = writer.Close() }()
	go func() {
		_, _ = io.WriteString(writer, initialize+"\n"+`{"jsonrpc":"2.0","id":"held","method":"tools/call","params":{"name":"wait","arguments":{}}}`+"\n")
		select {
		case <-started:
		case <-ctx.Done():
			return
		}
		_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"held"}}`+"\n")
		select {
		case <-cancelled:
		case <-ctx.Done():
		}
		_ = writer.Close()
	}()
	var output bytes.Buffer
	if err := server.Serve(ctx, in, &output); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("notification did not cancel the held call before the test deadline")
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("call did not receive cancellation")
	}
	if !strings.Contains(output.String(), `"isError":true`) || !strings.Contains(output.String(), "context canceled") {
		t.Fatalf("output=%s", output.String())
	}
}

type failingReader struct{ err error }

func TestConcurrentCallEndsWithStdioTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := Server{
		MaxRequestBytes: 64 << 10, ConcurrentCalls: true,
		CallTool: func(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		LogError: func(string, error) {},
	}
	input := initialize + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"held","arguments":{}}}` + "\n"
	var output bytes.Buffer
	if err := server.Serve(ctx, strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil || !strings.Contains(output.String(), "context canceled") {
		t.Fatalf("EOF did not cancel call: %s", output.String())
	}
}

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }
