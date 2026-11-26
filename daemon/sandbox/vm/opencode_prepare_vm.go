//go:build sandboxvm

package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
)

// RefreshOpenCodeGuestGrants is called with the current grants on retained-root
// refresh. No-grant refresh clears routing without deleting native accounts.
// hubMCP registers or removes the hub MCP server in the guest configuration.
func RefreshOpenCodeGuestGrants(ctx context.Context, sb *microsandbox.Sandbox, grants []sandbox.OAuthGrant, hubMCP bool) error {
	return seedOpenCodeGuest(ctx, sb, grants, true, hubMCP)
}

// seedOpenCodeGuest runs the guest initializer (opencode-seed), which has
// OpenCode create or migrate its store, validates it and seeds grants'
// credentials; configure also writes the guest configuration and routing.
// Callers run it only for a topic with OpenCode work.
func seedOpenCodeGuest(ctx context.Context, sb *microsandbox.Sandbox, grants []sandbox.OAuthGrant, configure, hubMCP bool) error {
	request := OpenCodeGuestRequest{Configure: configure, HubMCP: hubMCP, Seeds: []OpenCodeSeed{}}
	for _, grant := range grants {
		if grant.OAuth.OpenCode == nil {
			continue
		}
		seed, err := OpenCodeSeedFor(grant)
		if err != nil {
			return err
		}
		request.Seeds = append(request.Seeds, seed)
	}
	// A guest without OpenCode does not acquire its database during preparation.
	present, err := sb.Shell(ctx, "command -v opencode >/dev/null 2>&1")
	if err != nil {
		return errors.New("probe guest OpenCode executable failed")
	}
	if present.ExitCode() != 0 {
		if len(request.Seeds) != 0 {
			return errors.New("OpenCode OAuth grant requires a guest OpenCode executable")
		}
		return nil
	}
	// Version handling: an unsupported OpenCode fails before any command opens
	// or writes its store.
	if err := requireGuestOpenCodeVersion(ctx, sb); err != nil {
		return err
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return errors.New("encode OpenCode guest request failed")
	}
	output, stderr, code, err := guestHelper(ctx, sb, "opencode-seed", nil, encoded)
	if err != nil {
		return fmt.Errorf("guest OpenCode initializer: %w", err)
	}
	if code != 0 {
		return guestOpenCodeCommandFailure("guest OpenCode initializer", code, string(output), stderr)
	}
	return nil
}

// guestHelperOutputLimit bounds what a guest helper verb may answer on stdout.
const guestHelperOutputLimit = 4 << 20

// guestHelper runs one of the node binary's hidden guest verbs with body on its
// stdin and answers its stdout, the tail of its stderr and its exit code. An
// error is a helper that did not run to an exit.
func guestHelper(ctx context.Context, sb *microsandbox.Sandbox, verb string, env map[string]string, body []byte) (stdout []byte, stderr string, exit int, resultErr error) {
	return guestStdinExec(ctx, sb, LayerBinary, []string{verb}, env, body)
}

// guestStdinChunk bounds one stdin write: the SDK base64-frames each write
// into a single native call, so a large body travels in pieces.
const guestStdinChunk = 32 << 10

// guestStdinExec runs cmd with args as the image user, with body on its stdin,
// and answers its stdout, stderr and exit code, each bounded by
// guestHelperOutputLimit. Content that may be large travels this way, never in
// args or env, which Linux caps at 128 KiB per string. An error is a command
// that did not run to an exit.
//
// A command that exits before it has read all of stdin, such as a script whose
// first step failed, answers with its own stderr and exit status: a failed send
// does not stop the receive, and with a non-zero exit the send error is the
// consequence, not the cause, and is dropped. Only a command that exits 0 after
// a failed send is an error, since it acted on incomplete input.
//
// Disk integrity: error text is chosen by what the callers' strings can hold.
// The body may be a credential, so a send failure stays opaque. The args and
// env of both callers (the node binary's verb, the seed script's path and size)
// carry no secret, so a failed start keeps its cause.
func guestStdinExec(ctx context.Context, sb *microsandbox.Sandbox, cmd string, args []string, env map[string]string, body []byte) (stdout []byte, stderr string, exit int, resultErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	handle, err := sb.ExecStream(ctx, cmd, args, microsandbox.WithExecEnv(env), microsandbox.WithExecStdinPipe())
	if err != nil {
		return nil, "", 0, fmt.Errorf("start failed: %w", err)
	}
	defer func() {
		if err := handle.Close(); err != nil {
			resultErr = errors.Join(resultErr, errors.New("close failed"))
		}
	}()
	sink := handle.TakeStdin()
	if sink == nil {
		return nil, "", 0, errors.New("no stdin")
	}
	sent := make(chan error, 1)
	go func() {
		var err error
		for chunk := range slices.Chunk(body, guestStdinChunk) {
			var n int
			n, err = sink.WriteCtx(ctx, chunk)
			if err == nil && n != len(chunk) {
				err = errors.New("short stdin write")
			}
			if err != nil {
				break
			}
		}
		sent <- errors.Join(err, sink.Close())
	}()
	// Every return stops the sender, so a command that never reads its input
	// does not leave the goroutine blocked; the result of a send that ended
	// before the command did is read after Done.
	var sendErr error
	sendDone := false
	defer func() {
		cancel()
		if !sendDone {
			<-sent
		}
	}()
	var output bytes.Buffer
	var diagnostics bytes.Buffer
	exited := false
	for {
		event, err := handle.Recv(ctx)
		if err != nil {
			return nil, "", 0, fmt.Errorf("receive output failed: %w", err)
		}
		switch event.Kind {
		case microsandbox.ExecEventStdout:
			if output.Len()+len(event.Data) > guestHelperOutputLimit {
				return nil, "", 0, fmt.Errorf("output exceeds %d bytes", guestHelperOutputLimit)
			}
			output.Write(event.Data) // bytes.Buffer.Write never fails
		case microsandbox.ExecEventStderr:
			// Caller validation: bound helper diagnostics like its stdout, without
			// discarding the operation and native exit status at their start.
			if diagnostics.Len()+len(event.Data) > guestHelperOutputLimit {
				return nil, "", 0, fmt.Errorf("stderr exceeds %d bytes", guestHelperOutputLimit)
			}
			diagnostics.Write(event.Data)
		case microsandbox.ExecEventExited:
			exited, exit = true, event.ExitCode
		case microsandbox.ExecEventFailed:
			return nil, "", 0, errors.New("did not start")
		case microsandbox.ExecEventDone:
			if !exited {
				return nil, "", 0, errors.New("ended without an exit code")
			}
			if exit != 0 {
				return output.Bytes(), diagnostics.String(), exit, nil
			}
			// The command is gone, so a send still under way fails rather than
			// blocks; cancelling here could cut a finished send's close short.
			sendErr, sendDone = <-sent, true
			if sendErr != nil {
				return nil, "", 0, errors.New("send input failed")
			}
			return output.Bytes(), diagnostics.String(), exit, nil
		}
	}
}

func guestOpenCodeCommandFailure(command string, code int, stdout, stderr string) error {
	return fmt.Errorf("%s failed with exit %d\nstdout: %s\nstderr: %s", command, code, strings.TrimSpace(stdout), strings.TrimSpace(stderr))
}

// guestOpenCodeConfigDir answers the guest OpenCode's native configuration
// directory, or "" when the guest has no opencode on its PATH. An unsupported
// opencode is an error.
func guestOpenCodeConfigDir(ctx context.Context, sb *microsandbox.Sandbox) (string, error) {
	out, err := sb.Exec(ctx, LayerBinary, []string{"opencode-seed", "--config-dir"})
	if err != nil {
		return "", errors.New("resolve guest OpenCode native configuration directory failed")
	}
	if out.ExitCode() != 0 {
		return "", guestOpenCodeCommandFailure("guest OpenCode initializer", out.ExitCode(), out.Stdout(), out.Stderr())
	}
	dir := out.Stdout()
	if dir == "" {
		return "", nil
	}
	if !strings.HasPrefix(dir, "/") || strings.ContainsAny(dir, "\n\x00") {
		return "", errors.New("invalid guest OpenCode native configuration directory")
	}
	return dir, nil
}
