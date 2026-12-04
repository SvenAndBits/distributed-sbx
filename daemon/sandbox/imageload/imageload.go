// Package imageload puts a built OCI archive into the microsandbox runtime's
// own image cache, where Create's boot can find it. Docker and the runtime
// keep separate image stores: BuildKit's output lands in neither, so the
// completed archive from a project Dockerfile build is handed to `msb image load`, the
// fork's own archive importer, tagged with the reference the topic will boot
// from. The caller owns the file and keeps it until Load returns. --input
// reads that file directly, without the runtime's additional stdin spool.
package imageload

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Load reads the completed OCI archive at path into the runtime's cache under ref.
// Lines of the importer's output go to progress, which may be nil.
func Load(ctx context.Context, ref, path string, progress func(line string)) error {
	msb, err := resolveMSB()
	if err != nil {
		return err
	}

	// --quiet keeps the interactive progress renderer out of a stream nobody
	// watches; what the importer still says — and everything it says when it
	// fails — is relayed line by line and kept for the error.
	cmd := exec.CommandContext(ctx, msb, "image", "load", "--tag", ref, "--quiet", "--input", path)
	output, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("wire the import's output: %w", err)
	}
	cmd.Stdout = io.Discard

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the runtime's image import: %w", err)
	}
	// Drained to its end before Wait reaps the process, for the reason
	// dockerbuild's relay is: Wait closes the pipe, and the final lines are
	// the informative ones.
	tail := drain(output, progress)
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("the image import was cancelled: %w", context.Cause(ctx))
		}
		return fmt.Errorf("importing the built image into the runtime failed: %w\n%s", err, tail)
	}
	return nil
}

// drain relays the importer's output line by line and returns a bounded tail
// for the failure message.
func drain(output io.Reader, progress func(string)) string {
	const tailLines = 20
	var tail []string
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<10)
	for scanner.Scan() {
		line := scanner.Text()
		tail = append(tail, line)
		if len(tail) > tailLines {
			tail = tail[1:]
		}
		if progress != nil {
			progress(line)
		}
	}
	return strings.Join(tail, "\n")
}

// resolveMSB is the runtime binary the node located and named in MSB_PATH
// (setup.Located.Use) before any sandbox work, so the msb this package imports
// with is the msb the VM boots through. It inherits the node's MSB_HOME, so
// the image lands in the node's runtime home.
func resolveMSB() (string, error) {
	if path := os.Getenv(setup.MSBPathEnv); path != "" {
		return path, nil
	}
	return "", fmt.Errorf("no msb runtime binary: %s is unset; the node sets it when it locates the sandbox runtime", setup.MSBPathEnv)
}
