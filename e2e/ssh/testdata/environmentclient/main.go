// environmentclient is the process the API launch proof runs in a topic
// terminal. It never supplies an agent socket or Git config path: it exercises
// what the real node-created process inherited.
package main

import (
	"bufio"
	"context"
	"encoding/json"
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
		fmt.Fprintln(os.Stderr, "environment launch proof failed:", err)
		os.Exit(1)
	}
}

func run() (result error) {
	if len(os.Args) != 2 || os.Args[1] != "terminal" {
		return errors.New("usage: environment-probe terminal")
	}
	mode := os.Args[1]
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	facts := struct {
		Mode             string   `json:"mode"`
		UID              int      `json:"uid"`
		Socket           string   `json:"socket"`
		GitConfig        string   `json:"gitConfig"`
		Signed           bool     `json:"signed"`
		HostRuntimeEnv   []string `json:"hostRuntimeEnv"`
		CompanionRuntime string   `json:"companionRuntime"`
	}{Mode: mode, UID: os.Geteuid()}
	facts.Socket, facts.GitConfig = os.Getenv("SSH_AUTH_SOCK"), os.Getenv("GIT_CONFIG_GLOBAL")
	// env.vars is inherited at launch. Observe this public proof variable.
	facts.CompanionRuntime = os.Getenv("COMPANION_RUNTIME")
	for _, name := range []string{"DISTRIBUTED_SANDBOX_RUNTIME", "MICROSANDBOX_FFI_PATH", "MSB_PATH", "MSB_LIBKRUNFW_PATH", "MSB_HOME", "DISTRIBUTED_DATA_DIR"} {
		if _, present := os.LookupEnv(name); present {
			facts.HostRuntimeEnv = append(facts.HostRuntimeEnv, name)
		}
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", facts.Socket)
	if err != nil {
		return fmt.Errorf("inherited agent socket: %w", err)
	}
	defer func() { result = errors.Join(result, connection.Close()) }()
	if err := connection.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return fmt.Errorf("agent deadline: %w", err)
	}
	client := agent.NewClient(connection)
	keys, err := client.List()
	if err != nil || len(keys) == 0 {
		return errors.New("inherited agent returned no usable identity")
	}
	key, err := ssh.ParsePublicKey(keys[0].Blob)
	if err != nil {
		return fmt.Errorf("parse agent identity: %w", err)
	}
	flags := agent.SignatureFlags(0)
	if key.Type() == ssh.KeyAlgoRSA {
		flags = agent.SignatureFlagRsaSha512
	}
	payload := []byte("API-created environment signing proof")
	signature, err := client.SignWithFlags(key, payload, flags)
	if err != nil {
		return fmt.Errorf("sign through inherited authority: %w", err)
	}
	if err := key.Verify(payload, signature); err != nil {
		return fmt.Errorf("verify inherited authority: %w", err)
	}
	facts.Signed = true
	data, err := json.Marshal(facts)
	if err != nil {
		return fmt.Errorf("encode public observations: %w", err)
	}
	file := ".ssh-env-" + mode + ".json"
	if err := os.WriteFile(file+".next", data, 0o600); err != nil {
		return fmt.Errorf("write observations: %w", err)
	}
	if err := os.Rename(file+".next", file); err != nil {
		return fmt.Errorf("publish observations: %w", err)
	}
	fmt.Println("SSH_ENV_READY_" + mode)
	// Remain a real live terminal until the operator API ends it.
	commands := bufio.NewScanner(os.Stdin)
	for commands.Scan() {
	}
	if err := commands.Err(); err != nil {
		return fmt.Errorf("read operator input: %w", err)
	}
	return nil
}
