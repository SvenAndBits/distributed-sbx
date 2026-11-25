package opencode_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func script(t *testing.T, body string, args ...string) ([]byte, error) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "bash", append([]string{"-c", "source ./install.sh\n" + body, "install-test"}, args...)...)
	return command.CombinedOutput()
}

func TestPinnedTargets(t *testing.T) {
	for _, tc := range []struct{ os, arch, libc, target string }{
		{"Linux", "amd64", "glibc", "linux-x64-baseline"},
		{"Linux", "x86_64", "musl", "linux-x64-baseline-musl"},
		{"Linux", "arm64", "glibc", "linux-arm64"},
		{"Linux", "aarch64", "musl", "linux-arm64-musl"},
		{"Darwin", "x86_64", "", "darwin-x64-baseline"},
		{"Darwin", "arm64", "", "darwin-arm64"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			output, err := script(t, `target=$(opencode_target "$1" "$2" "$3")
opencode_artifact "$target"
printf '%s\n%s\n%s\n' "$target" "$OPENCODE_URL" "$OPENCODE_SHA256"`, tc.os, tc.arch, tc.libc)
			if err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			lines := strings.Fields(string(output))
			if len(lines) != 3 || lines[0] != tc.target || !strings.HasPrefix(lines[1], "https://github.com/anomalyco/opencode/releases/download/v2.2.6/opencode-"+tc.target+".") || len(lines[2]) != sha256.Size*2 {
				t.Fatalf("incorrect pinned artifact: %s", output)
			}
		})
	}
	output, err := script(t, `opencode_target Linux riscv64 glibc`)
	if err == nil || !strings.Contains(string(output), "Unsupported OpenCode target") {
		t.Fatalf("unsupported architecture: %v: %s", err, output)
	}
	output, err = exec.CommandContext(t.Context(), "bash", "install.sh", "--version").CombinedOutput()
	if err != nil || string(output) != "2.2.6\n" {
		t.Fatalf("version pin: %v: %s", err, output)
	}
}

func archive(t *testing.T, format string) []byte {
	t.Helper()
	// A real executable with a different version, not a substitute OpenCode CLI.
	executable, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	if format == "zip" {
		writer := zip.NewWriter(&buffer)
		file, err := writer.Create("opencode")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		compressed := gzip.NewWriter(&buffer)
		writer := tar.NewWriter(compressed)
		if err := writer.WriteHeader(&tar.Header{Name: "opencode", Size: int64(len(data)), Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := compressed.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buffer.Bytes()
}

func TestFailedInstallPreservesDestinationAndCleansDownload(t *testing.T) {
	for _, failure := range []string{"digest", "http", "truncated", "version-tar", "version-zip"} {
		t.Run(failure, func(t *testing.T) {
			format, target := "tar", "linux-x64-baseline"
			if failure == "version-zip" {
				format, target = "zip", "darwin-x64-baseline"
			}
			data := archive(t, format)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failure == "http" {
					http.Error(w, "fixture download failed", http.StatusServiceUnavailable)
					return
				}
				if failure == "truncated" {
					w.Header().Set("Content-Length", fmt.Sprint(len(data)+1))
				}
				if _, err := w.Write(data); err != nil {
					t.Errorf("serve archive: %v", err)
				}
			}))
			defer server.Close()
			digest := fmt.Sprintf("%x", sha256.Sum256(data))
			want := "OpenCode version must be 2.2.6"
			switch failure {
			case "digest":
				digest = strings.Repeat("0", sha256.Size*2)
				want = "FAILED"
			case "http":
				want = "503"
			case "truncated":
				want = "curl: (18)"
			}
			directory := t.TempDir()
			destination := filepath.Join(directory, "opencode")
			if err := os.WriteFile(destination, []byte("preserved executable"), 0o700); err != nil {
				t.Fatal(err)
			}
			output, err := script(t, `opencode_install "$1" "$2" "$3" "$4"`, destination, target, server.URL, digest)
			if err == nil || !strings.Contains(string(output), want) {
				t.Fatalf("expected %s: %v: %s", want, err, output)
			}
			preserved, err := os.ReadFile(destination)
			if err != nil || string(preserved) != "preserved executable" {
				t.Fatalf("destination changed: %v: %s", err, preserved)
			}
			entries, err := os.ReadDir(directory)
			if err != nil || len(entries) != 1 || entries[0].Name() != "opencode" {
				t.Fatalf("download cleanup failed: %v: %v", err, entries)
			}
		})
	}
}
