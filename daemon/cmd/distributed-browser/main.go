// distributed-browser forwards a launch request to the operator's hub.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const requestTimeout = 5 * time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "distributed-browser:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	// Defend the caller: one invocation represents exactly one launch.
	if len(args) != 1 {
		return errors.New("expected one HTTP or HTTPS URL")
	}
	if err := protocol.ValidateBrowserURL(args[0]); err != nil {
		return fmt.Errorf("invalid browser URL: %w", err)
	}
	endpoint, token := os.Getenv("DISTRIBUTED_ENDPOINT"), os.Getenv("DISTRIBUTED_VAULT_TOKEN")
	// The topic's Vault bearer is set only inside a sandbox; nothing else can name a topic.
	if endpoint == "" || token == "" {
		return errors.New("no distributed-sbx topic credential or endpoint; run this inside a sandboxed topic")
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return errors.New("cannot create browser request identity")
	}
	body, err := json.Marshal(protocol.BrowserRequest{ID: hex.EncodeToString(random[:]), URL: args[0]})
	if err != nil {
		return errors.New("cannot encode browser request")
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/browser", bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid distributed-sbx endpoint")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		// Transport errors may contain the endpoint or credentials; never print them.
		return errors.New("browser request could not reach distributed-sbx")
	}
	if err := response.Body.Close(); err != nil {
		return errors.New("cannot close browser response")
	}
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("browser request was not accepted (HTTP %d)", response.StatusCode)
	}
	return nil
}
