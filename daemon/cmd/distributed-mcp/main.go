// distributed-mcp forwards the hub's tools over the sandbox topic's MCP API.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/internal/mcpstdio"
)

const (
	mcpClientTimeout = 8 * time.Minute
	maxMCPBytes      = 4 << 20
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println("distributed-mcp version " + version)
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stopReading := context.AfterFunc(ctx, func() { _ = os.Stdin.Close() })
	defer stopReading()
	if len(os.Args) != 1 { // Caller validation: credentials are never accepted through argv.
		return fmt.Errorf("usage: distributed-mcp")
	}
	return serve(ctx, os.Stdin, os.Stdout, os.Getenv("DISTRIBUTED_ENDPOINT"), os.Getenv("DISTRIBUTED_MCP_TOKEN"))
}

func serve(ctx context.Context, in io.Reader, out io.Writer, endpoint, token string) error {
	if endpoint == "" || token == "" { // Caller configuration must supply the VM's endpoint and topic credential.
		return fmt.Errorf("DISTRIBUTED_ENDPOINT and DISTRIBUTED_MCP_TOKEN are required")
	}
	client := &http.Client{Timeout: mcpClientTimeout}
	request := func(ctx context.Context, method, path string, body []byte) (json.RawMessage, error) {
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(endpoint, "/")+path, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("build node MCP request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("call node MCP API: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read node MCP response: %w", err)
		}
		if len(data) > maxMCPBytes { // Bound node responses before retaining them in the stdio process.
			return nil, fmt.Errorf("node MCP response exceeds %d bytes", maxMCPBytes)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("node MCP API: %s: %s", resp.Status, strings.TrimSpace(string(data)))
		}
		if !json.Valid(data) {
			return nil, fmt.Errorf("node MCP API returned invalid JSON")
		}
		return data, nil
	}
	err := (mcpstdio.Server{
		ConcurrentCalls: true,
		MaxRequestBytes: maxMCPBytes,
		ListTools: func(ctx context.Context) (json.RawMessage, error) {
			return request(ctx, http.MethodGet, "/mcp/tools", nil)
		},
		CallTool: func(ctx context.Context, name string, arguments json.RawMessage) (json.RawMessage, error) {
			// MCP permits omitting arguments for a tool with no inputs.
			if len(arguments) == 0 {
				arguments = json.RawMessage(`{}`)
			}
			body, err := json.Marshal(struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}{name, arguments})
			if err != nil {
				return nil, fmt.Errorf("encode node MCP call: %w", err)
			}
			return request(ctx, http.MethodPost, "/mcp/calls", body)
		},
		LogError: func(operation string, err error) {
			if err != nil {
				log.Printf("%s: %v", operation, err)
			}
		},
	}).Serve(ctx, in, out)
	if err != nil {
		return fmt.Errorf("serve hub MCP: %w", err)
	}
	return nil
}
