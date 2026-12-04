// Command docker-credential-distributed answers Docker's credential helper
// protocol inside a sandbox guest, for the registry hosts the operator approved
// with guest access.
//
// It is its own binary rather than a distributed-vault verb because Docker
// decides the name: a `credHelpers` entry saying `distributed` makes the CLI
// exec `docker-credential-distributed` on the PATH, and nothing about that is
// ours to redirect.
//
// The protocol, as the CLI speaks it: one verb as the only argument, the
// request on stdin, the answer on stdout. `get` takes the registry's server URL
// and answers a JSON credential; `list` answers what is stored; `store` and
// `erase` take a write nobody here performs. An error is printed on stdout and
// the process exits non-zero, and one exact sentence — "credentials not found
// in native keychain" — is how the CLI is told to move on to its next
// credential source rather than fail the pull.
//
// Nothing is stored. Every `get` asks the node, which asks the hub, which mints
// a token from the approved mapping's service account; the token lives for the
// pull and is never written down.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	vaultexec "github.com/SvenAndBits/distributed-sbx/v2/vault/exec"
)

// Set by the same release linker flags as the guest layer's other binaries.
var version = "dev"

// registryUsername is the fixed username Google's Artifact Registry and
// Container Registry expect beside an OAuth access token.
const registryUsername = "oauth2accesstoken"

// notFound is the exact text the Docker CLI compares against to decide that a
// helper simply has no credential for a host. Anything else it reads as the
// helper failing, which fails the pull instead of falling through.
const notFound = "credentials not found in native keychain"

// maxRequest bounds what a `get` reads: the request is one server URL, and a
// stdin that never ends must not become this process's memory.
const maxRequest = 64 << 10

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintf(stderr, "usage: docker-credential-distributed <get|store|erase|list|version>\n")
		return 1
	}
	switch args[0] {
	case "get":
		return get(ctx, stdin, stdout)
	case "store", "erase":
		// Nothing is stored, so there is nothing to write or remove. Both
		// succeed: a helper that refuses them makes `docker login` and
		// `docker logout` fail on a host it is otherwise answering for.
		_, _ = io.Copy(io.Discard, io.LimitReader(stdin, maxRequest))
		return 0
	case "list":
		// A credential exists only while a pull is asking for one, so there is
		// never anything to list. The empty object is the protocol's way to say
		// so; an error here would look like a broken helper.
		_, _ = fmt.Fprintln(stdout, "{}")
		return 0
	case "version":
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "docker-credential-distributed: unknown command %q\n", args[0])
		return 1
	}
}

func get(ctx context.Context, stdin io.Reader, stdout io.Writer) int {
	asked, err := io.ReadAll(io.LimitReader(stdin, maxRequest))
	if err != nil {
		_, _ = fmt.Fprintln(stdout, "could not read the registry server from stdin")
		return 1
	}
	server := strings.TrimSpace(string(asked))
	authority, err := vault.CanonicalRegistryServer(server)
	if err != nil {
		// A host this release could never have an approval for — a literal
		// address, a suffix, an unparseable line. Docker's next source may
		// still have a credential for it, so this is "not found", not an error.
		_, _ = fmt.Fprintln(stdout, notFound)
		return 1
	}
	client, err := vaultexec.NewClient(os.Getenv("DISTRIBUTED_ENDPOINT"), os.Getenv("DISTRIBUTED_VAULT_TOKEN"))
	if err != nil {
		// Outside a sandbox guest there is no node to ask and no topic to be.
		// That is the helper being misconfigured, not the host being unmapped.
		_, _ = fmt.Fprintln(stdout, err)
		return 1
	}
	token, err := client.RegistryToken(ctx, authority)
	if errors.Is(err, vaultexec.ErrGrantUnavailable) {
		_, _ = fmt.Fprintln(stdout, notFound)
		return 1
	}
	if err != nil {
		_, _ = fmt.Fprintln(stdout, err)
		return 1
	}
	// ServerURL is echoed as the CLI wrote it, not as the approval spells it:
	// it is the CLI's own key for what it asked about.
	if err := json.NewEncoder(stdout).Encode(struct {
		ServerURL string
		Username  string
		Secret    string
	}{server, registryUsername, token.AccessToken}); err != nil {
		_, _ = fmt.Fprintln(stdout, "could not write the credential")
		return 1
	}
	return 0
}
