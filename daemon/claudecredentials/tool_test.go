package claudecredentials

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecurityPayload(t *testing.T) {
	for _, payload := range [][]byte{[]byte(`{"ascii":"quote\"slash\\"}`), []byte(" {\"unicode\":\"日本語\"}\n")} {
		for _, output := range [][]byte{append(bytes.Clone(payload), '\n'), []byte(hex.EncodeToString(payload) + "\n")} {
			actual, err := securityPayload(output)
			if err != nil || !bytes.Equal(actual, payload) {
				t.Fatal("tool output changed credential bytes or its trailing newline")
			}
		}
	}
	for _, data := range [][]byte{[]byte(`null`), []byte(`[]`), []byte(`private-invalid-output`), bytes.Repeat([]byte("x"), maxDocumentBytes+1)} {
		_, err := securityPayload(data)
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != Malformed || strings.Contains(err.Error(), "private-invalid-output") {
			t.Fatal("invalid tool output was accepted or exposed")
		}
	}
}

func TestSecurityToolOutputLimit(t *testing.T) {
	var out toolOutput
	data := bytes.Repeat([]byte("x"), 2*maxDocumentBytes+2)
	n, err := out.Write(data)
	if err != nil || n != len(data) || !out.oversized || out.buffer.Len() != 2*maxDocumentBytes+1 {
		t.Fatal("tool output was not bounded and drained")
	}
	if _, err := out.Write(data); err != nil || out.buffer.Len() != 2*maxDocumentBytes+1 {
		t.Fatal("tool output grew beyond limit")
	}
}

func TestSecurityToolOutputCopyLimit(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error("close tool output pipe failed")
		}
	}()
	data := bytes.Repeat([]byte("x"), 2*maxDocumentBytes+2)
	done := make(chan struct{})
	var written int
	var writeErr error
	go func() {
		defer close(done)
		written, writeErr = writer.Write(data)
		if err := writer.Close(); writeErr == nil {
			writeErr = err
		}
	}()
	var out toolOutput
	// PipeReader has no WriterTo. This exercises io.Copy's destination
	// ReaderFrom optimization, which an embedded bytes.Buffer used to expose.
	copied, err := io.Copy(&out, reader)
	if err != nil {
		_ = reader.CloseWithError(err)
	}
	<-done
	if err != nil || writeErr != nil || written != len(data) || copied != int64(len(data)) {
		t.Fatal("tool output copy did not drain the complete pipe")
	}
	if !out.oversized || out.buffer.Len() != 2*maxDocumentBytes+1 {
		t.Fatal("tool output copy bypassed the retention limit")
	}
}

func TestSecurityExitCategories(t *testing.T) {
	for code, want := range map[int]Failure{44: Missing, 45: Unavailable, 36: Denied, 29: Denied, 51: Denied, 128: Denied, 1: Unavailable, 145: Unavailable} {
		var failure *Error
		if !errors.As(securityExitError(code), &failure) || failure.Kind != want {
			t.Fatalf("incorrect category for tool exit %d", code)
		}
	}
}

func TestSecurityDuplicateExitDependsOnOperation(t *testing.T) {
	duplicate := securityExitError(45)
	var failure *Error
	if !errors.As(duplicate, &failure) || failure.Kind != Unavailable || failure.ExitCode != 45 {
		t.Fatal("generic duplicate exit was misclassified or lost its exit code")
	}
	if duplicate.Error() != "Claude Keychain: unavailable (security exit 45)" {
		t.Fatal("duplicate exit diagnostic did not retain the safe tool outcome")
	}
	if !errors.As(securityInitializationError(duplicate), &failure) || failure.Kind != Conflict || failure.Status != -25299 {
		t.Fatal("add-only duplicate exit was not classified as a creation conflict")
	}
	for _, err := range []error{nil, securityExitError(44), securityExitError(36), securityExitError(1)} {
		if !errors.Is(securityInitializationError(err), err) {
			t.Fatal("initialization changed an unrelated tool outcome")
		}
	}
}

func TestSecurityMissingExplicitPathRefusedBeforeExec(t *testing.T) {
	profile := Profile{Service: "synthetic", Account: "synthetic"}
	path := filepath.Join(t.TempDir(), "missing.keychain-db")
	_, err := runSecurity(path, profile, "find-generic-password", "-w")
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != Unavailable {
		t.Fatal("missing explicit store was not refused before execution")
	}
	for _, invalid := range []Profile{{}, {Service: "service\x00truncated", Account: "account"}, {Service: "service", Account: "account\x00truncated"}} {
		if err := validateToolTarget("", invalid); !errors.As(err, &failure) || failure.Kind != InvalidRequest {
			t.Fatal("invalid tool selector was accepted")
		}
	}
}
