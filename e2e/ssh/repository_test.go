package sshproof

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestRepositoryReportsGitExitBeforeClientClosesInput(t *testing.T) {
	t.Parallel()
	const exchangeTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), exchangeTimeout)
	defer cancel()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	directory, _ := ModuleRepository(t, ctx)
	server := ServeRepository(t, ctx, directory, []ssh.PublicKey{signer.PublicKey()})
	_, _, hostKey, _, _, err := ssh.ParseKnownHosts([]byte(server.KnownHost))
	if err != nil {
		t.Fatal(err)
	}
	client, err := ssh.Dial("tcp", server.Address, &ssh.ClientConfig{User: "git", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.FixedHostKey(hostKey), Timeout: exchangeTimeout})
	if err != nil {
		t.Fatal(err)
	}
	closeClient := sync.OnceValue(client.Close)
	defer func() {
		if err := closeClient(); err != nil {
			t.Error(err)
		}
	}()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Start("git-upload-pack '/module.git'"); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		for {
			var header [4]byte
			if _, err := io.ReadFull(stdout, header[:]); err != nil {
				finished <- err
				return
			}
			size, err := strconv.ParseUint(string(header[:]), 16, 16)
			if err != nil {
				finished <- err
				return
			}
			if size == 0 {
				break
			}
			if _, err := io.CopyN(io.Discard, stdout, int64(size)-int64(len(header))); err != nil {
				finished <- err
				return
			}
		}
		// End Git negotiation, deliberately leaving the SSH write half open.
		// The server must deliver exit-status before we close that input.
		if _, err := io.WriteString(stdin, "0000"); err != nil {
			finished <- err
			return
		}
		finished <- session.Wait()
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		if err := closeClient(); err != nil {
			t.Error(err)
		}
		err := <-finished
		t.Fatalf("Git exit-status waited for client input to close; session result: %v", err)
	}
}
