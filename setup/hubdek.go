package setup

// The systemd-creds seam and the unit drop-in for the hub's encryption-at-rest
// bootstrap. This is the part with no cryptography in it: it seals opaque bytes
// through systemd-creds and teaches the unit to unseal them at boot. The DEK, the
// recovery keyslot and the crypto around them live on the hub side, which is what
// keeps this package free of the hub's store — `setup` is shared with the node
// daemon, and the node must not compile the hub in.
//
// The hub itself never links a TPM library and never calls systemd-creds:
// systemd owns the hardware, and the hub only ever reads the plaintext DEK
// systemd unseals into $CREDENTIALS_DIRECTORY/hub-dek. This prepares what systemd
// unseals. Every systemd-creds call is behind the Sealer seam, so the hub-side
// orchestration runs against a fake without a TPM; only the real seal and unseal
// need TPM hardware.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// credName is the credential name the DEK is sealed under. It is bound into the
// sealed blob by `systemd-creds encrypt --name=`, and systemd refuses to unseal
// it under a LoadCredentialEncrypted whose id is anything else — so this one
// word appears in the seal, in the drop-in, and as the basename systemd places
// the plaintext at, and all three have to agree.
const credName = "hub-dek"

const (
	dropinFileMode  = 0o644
	dropinDirName   = "distributed-hubd.service.d"
	dropinCredsFile = "hub-dek.conf"
)

// Sealer is the systemd-creds seam. It answers whether the machine has a TPM2
// and seals a DEK to it. The real implementation shells out to systemd-creds;
// tests fill in a fake, so the bootstrap and recovery orchestration run without
// a TPM and the real seal is validated only where there is one.
type Sealer interface {
	// HasTPM2 reports whether this machine has a usable TPM2.
	HasTPM2(ctx context.Context) (bool, error)

	// Seal wraps the DEK to the machine's TPM2, bound to its presence and not to
	// PCRs, and returns the credential bytes LoadCredentialEncrypted reads. The
	// DEK is never an argument: it is fed on stdin, because a process's argv is
	// readable by everything on the machine.
	Seal(ctx context.Context, dek []byte) ([]byte, error)
}

// SealerOrDefault is the Sealer this host uses: the one a test set, or the real
// systemd-creds. The hub-side bootstrap resolves it through here so a test can
// pass a fake while production reaches the real binary.
func (h Host) SealerOrDefault() Sealer {
	if h.Sealer != nil {
		return h.Sealer
	}

	return systemdCreds{}
}

// systemdCreds is the real Sealer: it runs systemd-creds. The hub binary never
// reaches this — only setup and recover do, and only on Linux.
type systemdCreds struct{}

// HasTPM2 asks systemd-creds. `has-tpm2 -q` says nothing and sets its exit code:
// zero when firmware, driver and system all support a TPM2. A non-zero exit is a
// definite "no" rather than a failure — the machine answered — while a
// systemd-creds that could not run at all is the error it is.
func (systemdCreds) HasTPM2(ctx context.Context) (bool, error) {
	_, err := runCreds(ctx, nil, hasTPM2Args()...)
	if err == nil {
		return true, nil
	}

	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return false, nil
	}

	return false, fmt.Errorf("setup: ask systemd-creds about the TPM2: %w", err)
}

// Seal wraps the DEK to the TPM2 with `--with-key=tpm2`: the TPM's storage root
// key alone, no host key beside it. No `--tpm2-pcrs` is passed, so the seal is
// bound to the TPM's presence and not to any measured boot state — a kernel,
// firmware or bootloader update moves a PCR and would otherwise lock the hub out
// of its own secrets on the next reboot. That trade is the operator's, stated in
// the design.
func (systemdCreds) Seal(ctx context.Context, dek []byte) ([]byte, error) {
	out, err := runCreds(ctx, dek, sealArgs()...)
	if err != nil {
		return nil, fmt.Errorf("setup: seal the DEK to the TPM2: %w", err)
	}

	return out, nil
}

// sealArgs is the systemd-creds command that seals the DEK, pulled out so a test
// can hold it to the two decisions that matter: it names the credential hub-dek,
// so LoadCredentialEncrypted can unseal it, and it passes no --tpm2-pcrs, so the
// seal is bound to the TPM's presence and not to a boot state an update moves.
func sealArgs() []string {
	return []string{"encrypt", "--name=" + credName, "--with-key=tpm2", "-", "-"}
}

// hasTPM2Args probes for a usable TPM2 quietly, answering in its exit code.
func hasTPM2Args() []string {
	return []string{"has-tpm2", "-q"}
}

// runCreds runs systemd-creds with stdin fed from in and answers with its
// stdout. stderr is folded into the error, because `exit status 1` on its own
// tells an operator nothing about why a seal failed.
func runCreds(ctx context.Context, in []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "systemd-creds", args...)
	if in != nil {
		cmd.Stdin = bytes.NewReader(in)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(stderr.String())
		if said == "" {
			return nil, err //nolint:wrapcheck // HasTPM2 inspects this for *exec.ExitError
		}

		return nil, fmt.Errorf("%w: %s", err, said)
	}

	return stdout.Bytes(), nil
}

// WriteCredentialDropin points the unit at the sealed DEK. It writes a drop-in
// carrying LoadCredentialEncrypted=hub-dek:<path>, so at boot systemd unseals
// the credential through the TPM and places the plaintext DEK at
// $CREDENTIALS_DIRECTORY/hub-dek — the path the hub already reads.
//
// A drop-in rather than an edit of the shipped unit: the package owns the unit
// file and overwrites it on upgrade, so an edit would be lost, while a drop-in
// under `.d/` survives and is what systemd is built to layer.
func (h Host) WriteCredentialDropin(scope Scope, wrappedPath string) (string, error) {
	base, err := h.dropinDir(scope)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, dropinDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("setup: make the drop-in directory %s: %w", dir, err)
	}

	path := filepath.Join(dir, dropinCredsFile)
	content := "# Written by `distributed-hubd setup`: the hub's data encryption key,\n" +
		"# sealed to this machine's TPM2, unsealed here at boot.\n" +
		"[Service]\n" +
		"LoadCredentialEncrypted=" + credName + ":" + wrappedPath + "\n"
	if err := os.WriteFile(path, []byte(content), dropinFileMode); err != nil {
		return "", fmt.Errorf("setup: write the credential drop-in %s: %w", path, err)
	}

	return path, nil
}

// dropinDir is where a drop-in for one scope belongs: under /etc for the system
// unit, under the operator's config for the user unit. Root-prefixed like the
// other unit paths, so a test writes into its temporary directory.
func (h Host) dropinDir(scope Scope) (string, error) {
	if scope == System {
		return filepath.Join(h.root(), "etc", "systemd", "system"), nil
	}

	home, err := h.home()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, ".config", "systemd", "user"), nil
}

// DaemonReload makes systemd re-read the unit files, so a freshly written
// drop-in is seen before the unit is started. A no-op where there is no systemd.
func (h Host) DaemonReload(ctx context.Context, scope Scope) error {
	return h.systemctl(ctx, scope, "daemon-reload")
}
