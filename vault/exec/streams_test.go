//go:build unix

package vaultexec

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type failingOutput struct{ calls atomic.Int32 }

func (w *failingOutput) Write([]byte) (int, error) {
	w.calls.Add(1)
	return 0, errors.New("private-output-sink-error")
}

type outputProcessReport struct {
	PID      int    `json:"pid"`
	ADC      string `json:"adc"`
	Endpoint string `json:"endpoint"`
}

func TestFailedOutputProcess(t *testing.T) {
	mode := os.Getenv("VAULT_FAILED_OUTPUT_MODE")
	if mode == "" {
		return
	}
	signal.Ignore(syscall.SIGPIPE)
	terminated := make(chan os.Signal, 1)
	output, metadata := os.Stdout, os.Stderr
	switch mode {
	case "stdout-graceful":
		signal.Notify(terminated, syscall.SIGTERM)
	case "stderr-stubborn":
		output, metadata = os.Stderr, os.Stdout
		signal.Ignore(syscall.SIGTERM)
	default:
		t.Fatal("unknown output-process fixture mode")
	}
	path := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	adc := readADC(t, path)
	if err := json.NewEncoder(metadata).Encode(outputProcessReport{os.Getpid(), path, adc.TokenURL}); err != nil {
		t.Fatal(err)
	}
	input := bufio.NewReader(os.Stdin)
	if line, err := input.ReadString('\n'); err != nil || line != "write\n" {
		t.Fatal("output process did not receive its start instruction")
	}
	// This single write exceeds the default pipe capacity on Linux and macOS.
	// Ignoring SIGPIPE lets the fixture assert that the reader actually closed.
	const outputFloodBytes = 4 << 20
	if _, err := output.Write(make([]byte, outputFloodBytes)); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("failed output pipe was not closed: %v", err)
	}
	if _, err := fmt.Fprintln(metadata, "pipe-closed"); err != nil {
		t.Fatal(err)
	}
	if mode == "stdout-graceful" {
		<-terminated
		signal.Stop(terminated)
		os.Exit(42)
	}
	// The parent keeps stdin open. Only the runtime's kill deadline can finish
	// this child, which deliberately ignores both SIGPIPE and SIGTERM.
	if _, err := input.ReadString('\n'); err != nil {
		t.Fatalf("stubborn child's input closed before it was killed: %v", err)
	}
	t.Fatal("stubborn child unexpectedly continued")
}

func TestOutputFailureTerminatesAndReapsChild(t *testing.T) {
	for _, mode := range []string{"stdout-graceful", "stderr-stubborn"} {
		t.Run(mode, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/vault/profiles" {
					t.Error("output fixture unexpectedly requested a token")
				}
				writeProfiles(t, w, approvedProfile())
			})
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("VAULT_FAILED_OUTPUT_MODE", mode)
			const fixtureDeadline = 3 * terminationGrace
			ctx, cancel := context.WithTimeout(t.Context(), fixtureDeadline)
			defer cancel()
			stdin, input, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stdin.Close() }()
			defer func() { _ = input.Close() }()
			metadata, metadataWriter, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = metadata.Close() }()
			if err := metadata.SetReadDeadline(time.Now().Add(fixtureDeadline)); err != nil {
				t.Fatal(err)
			}
			writer := &failingOutput{}
			opts := Options{
				Args: []string{executable, "-test.run=^TestFailedOutputProcess$"}, Env: os.Environ(),
				Stdin: stdin, Stdout: writer, Stderr: metadataWriter,
			}
			expectedCode, expectedStream := 42, "stdout"
			if mode == "stderr-stubborn" {
				opts.Stdout, opts.Stderr = metadataWriter, writer
				expectedCode, expectedStream = 128+int(syscall.SIGKILL), "stderr"
			}
			result := make(chan shellResult, 1)
			go func() {
				code, err := Run(ctx, client, "deploy", opts)
				result <- shellResult{code, errors.Join(err, metadataWriter.Close())}
			}()
			reader := bufio.NewReader(metadata)
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			var report outputProcessReport
			if err := json.Unmarshal([]byte(line), &report); err != nil || report.PID <= 0 {
				t.Fatalf("invalid output-process ready report: %q: %v", line, err)
			}
			completed := false
			defer func() {
				if !completed {
					// A failed assertion must not leave the producer alive or unreaped.
					cancel()
					_ = syscall.Kill(-report.PID, syscall.SIGKILL)
					<-result
				}
			}()
			if _, err := fmt.Fprintln(input, "write"); err != nil {
				t.Fatal(err)
			}
			if line, err := reader.ReadString('\n'); err != nil || line != "pipe-closed\n" {
				t.Fatalf("producer did not observe the closed pipe: %q: %v", line, err)
			}
			select {
			case result := <-result:
				completed = true
				if ctx.Err() != nil {
					t.Fatal("output failure relied on the fixture's cancellation watchdog")
				}
				if result.code != expectedCode || result.err == nil || !strings.Contains(result.err.Error(), "copy command "+expectedStream+" failed") {
					t.Fatalf("output failure result: code=%d err=%v", result.code, result.err)
				}
				if strings.Contains(result.err.Error(), "private") {
					t.Fatal("output failure exposed the writer's private error")
				}
			case <-ctx.Done():
				t.Fatal("output failure did not trigger bounded process cleanup")
			}
			if writer.calls.Load() != 1 {
				t.Fatalf("failed output writer calls=%d, want 1", writer.calls.Load())
			}
			var status syscall.WaitStatus
			if _, err := syscall.Wait4(report.PID, &status, syscall.WNOHANG, nil); !errors.Is(err, syscall.ECHILD) {
				t.Fatalf("output-failing child was not reaped: %v", err)
			}
			assertCleaned(t, report.ADC, report.Endpoint)
		})
	}
}
