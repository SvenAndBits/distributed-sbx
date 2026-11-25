package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPForwardsToolsOverHTTP(t *testing.T) {
	var called bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mcp_topic" {
			t.Error("missing topic bearer")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /mcp/tools":
			_, _ = w.Write([]byte(`{"tools":[{"name":"list_topics","inputSchema":{"type":"object"}}]}`))
		case "POST /mcp/calls":
			var call struct {
				Name      string
				Arguments json.RawMessage
			}
			if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
				t.Error(err)
			}
			if call.Name != "list_topics" || string(call.Arguments) != `{}` {
				t.Errorf("call = %+v", call)
			}
			called = true
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"topics"}]}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	input := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_topics"}}
`)
	var output bytes.Buffer
	stdin, inputWriter := io.Pipe()
	stdout, outputWriter := io.Pipe()
	defer func() { _ = stdin.Close(); _ = inputWriter.Close(); _ = stdout.Close(); _ = outputWriter.Close() }()
	done := make(chan error, 1)
	go func() {
		err := serve(t.Context(), stdin, outputWriter, server.URL, "mcp_topic")
		_ = outputWriter.Close()
		done <- err
	}()
	go func() {
		if _, err := io.Copy(inputWriter, input); err != nil {
			t.Error(err)
		}
	}()
	decoder := json.NewDecoder(stdout)
	for range 3 {
		var response json.RawMessage
		if err := decoder.Decode(&response); err != nil {
			t.Fatal(err)
		}
		_, _ = output.Write(response)
	}
	_ = inputWriter.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !called || !strings.Contains(output.String(), `"text":"topics"`) || !strings.Contains(output.String(), `"name":"list_topics"`) {
		t.Fatal(output.String())
	}
}

func TestMCPRequiresTopicConfiguration(t *testing.T) {
	if err := serve(t.Context(), strings.NewReader(""), &bytes.Buffer{}, "http://node", ""); err == nil {
		t.Fatal("accepted missing topic credential")
	}
}
