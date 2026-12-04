package fleetagent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// This fixture tests the relay's wire conversion and independent client
// cancellation with real sockets/cryptography. It is not a hub authorization
// fixture: host proofs, shares and approvals require the merged hub integration.
type wireAuthority struct {
	signer             ssh.Signer
	key                sshkeys.Key
	next               atomic.Uint64
	waiting, cancelled chan struct{}
}

func (a *wireAuthority) FleetOpen(context.Context, string, uint64, sshkeys.Binding) (string, error) {
	return fmt.Sprint(a.next.Add(1)), nil
}

func (a *wireAuthority) FleetBind(context.Context, string, []byte) error {
	return errors.New("fixture does not authorize host proofs")
}

func (a *wireAuthority) FleetIdentities(context.Context, string) ([]fleet.Identity, error) {
	return []fleet.Identity{{MachineID: "one", Key: a.key}, {MachineID: "two", Key: a.key}}, nil
}

func (a *wireAuthority) FleetSign(ctx context.Context, _, machine string, data []byte, _ agent.SignatureFlags) (*ssh.Signature, error) {
	if machine == "one" {
		close(a.waiting)
		<-ctx.Done()
		close(a.cancelled)
		return nil, ctx.Err()
	}
	return a.signer.Sign(rand.Reader, data)
}
func (a *wireAuthority) FleetClose(context.Context, string) error { return nil }

func wireFixture(t *testing.T) (*wireAuthority, Open) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	a := &wireAuthority{signer: signer, key: sshkeys.Key{ID: "shared-credential", Label: "shared", PublicKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey()))}, waiting: make(chan struct{}), cancelled: make(chan struct{})}
	return a, func(ctx context.Context, machine string) (Session, error) {
		socket, err := a.FleetOpen(ctx, "topic", 1, sshkeys.Binding{})
		if err != nil {
			return nil, err
		}
		return &Client{Authority: a, Socket: socket, Machine: machine, Validate: func(ctx context.Context) error { return ctx.Err() }}, nil
	}
}

func proveIndependentClients(t *testing.T, ctx context.Context, paths []string, a *wireAuthority) {
	t.Helper()
	blocked, err := (&net.Dialer{}).DialContext(ctx, "unix", paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Close() //nolint:errcheck // explicit close is asserted below.
	data := []byte("wire adapter payload")
	request := append([]byte{13}, ssh.Marshal(struct {
		Key, Data []byte
		Flags     uint32
	}{a.signer.PublicKey().Marshal(), data, 0})...)
	if err := sshagent.WriteFrame(blocked, request); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.waiting:
	case <-ctx.Done():
		t.Fatal("first client did not reach signing")
	}
	other, err := (&net.Dialer{}).DialContext(ctx, "unix", paths[1])
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close() //nolint:errcheck // test connection only.
	if err := other.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := sshagent.WriteFrame(other, []byte{11}); err != nil {
		t.Fatal(err)
	}
	identities, err := sshagent.ReadFrame(other)
	if err != nil {
		t.Fatal(err)
	}
	if len(identities) < 5 || !bytes.Equal(identities[:5], []byte{12, 0, 0, 0, 1}) {
		t.Fatalf("listener returned unfiltered identities: %x", identities)
	}
	if err := sshagent.WriteFrame(other, request); err != nil {
		t.Fatal(err)
	}
	response, err := sshagent.ReadFrame(other)
	if err != nil {
		t.Fatalf("second machine blocked behind first: %v", err)
	}
	if response[0] != 14 {
		t.Fatalf("second machine did not sign: %x", response)
	}
	var reply struct{ Signature []byte }
	if err := ssh.Unmarshal(response[1:], &reply); err != nil {
		t.Fatal(err)
	}
	var signature ssh.Signature
	if err := ssh.Unmarshal(reply.Signature, &signature); err != nil {
		t.Fatal(err)
	}
	if err := a.signer.PublicKey().Verify(data, &signature); err != nil {
		t.Fatal(err)
	}
	if err := blocked.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.cancelled:
	case <-ctx.Done():
		t.Fatal("disconnected client approval was not cancelled")
	}
}

func TestHostIndependentMachineSockets(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a, open := wireFixture(t)
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, id := range []string{"one", "two"} {
		path := fleet.TargetAgentPath(directory, id)
		listener, err := Listen(ctx, path, id, open, func(err error) { t.Error(err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := listener.Close(); err != nil {
				t.Error(err)
			}
		})
		paths = append(paths, path)
	}
	proveIndependentClients(t, ctx, paths, a)
}

func TestUnsupportedAgentOperationsNeverReachAuthority(t *testing.T) {
	client := &Client{Validate: func(context.Context) error { return nil }}
	for _, payload := range [][]byte{{17}, append([]byte{27}, ssh.Marshal(struct{ Name string }{"unknown@example.com"})...)} {
		response, err := client.Handle(t.Context(), payload)
		if err != nil {
			t.Fatal(err)
		}
		if len(response) != 1 || (response[0] != 5 && response[0] != 28) {
			t.Fatalf("unexpected agent reply: %x", response)
		}
	}
	if _, err := client.Handle(t.Context(), nil); err == nil {
		t.Fatal("empty frame accepted")
	}
}
