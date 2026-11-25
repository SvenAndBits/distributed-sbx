// sessionclient is a keyless guest test client. Stdio carries test commands and
// outcome metadata only; agent messages and their payloads travel exclusively
// through the real Unix socket and production runtime broker.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "SSH session client failed")
		os.Exit(1)
	}
}

func run() (result error) {
	if len(os.Args) != 2 {
		return fmt.Errorf("public key path required")
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		return fmt.Errorf("read public identity: %w", err)
	}
	public, _, _, _, err := ssh.ParseAuthorizedKey(data)
	if err != nil {
		return fmt.Errorf("parse public identity: %w", err)
	}
	connection, err := net.DialTimeout("unix", os.Getenv("SSH_AUTH_SOCK"), 5*time.Second)
	if err != nil {
		return fmt.Errorf("open agent socket: %w", err)
	}
	defer func() {
		if err := connection.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			result = errors.Join(result, err)
		}
	}()
	client := agent.NewClient(connection)
	fmt.Println("client-ready")
	commands := bufio.NewScanner(os.Stdin)
	for commands.Scan() {
		if err := connection.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return fmt.Errorf("bound agent request: %w", err)
		}
		switch commands.Text() {
		case "list":
			keys, err := client.List()
			if err != nil {
				fmt.Println("denied")
			} else {
				fmt.Printf("identities %d\n", len(keys))
			}
		case "sign":
			flags := agent.SignatureFlags(0)
			if public.Type() == ssh.KeyAlgoRSA {
				flags = agent.SignatureFlagRsaSha512
			}
			payload := []byte("T9_AGENT_PAYLOAD_PRIVATE_SENTINEL_6323d1c4")
			signature, err := client.SignWithFlags(public, payload, flags)
			if err != nil {
				fmt.Println("denied")
				continue
			}
			if err := public.Verify(payload, signature); err != nil {
				return fmt.Errorf("verify agent signature: %w", err)
			}
			fmt.Println("signed")
		case "stop":
			return nil
		default:
			return fmt.Errorf("unknown test command")
		}
	}
	if err := commands.Err(); err != nil {
		return fmt.Errorf("read test command: %w", err)
	}
	return nil
}
