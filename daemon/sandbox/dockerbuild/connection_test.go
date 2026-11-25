package dockerbuild

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsolatedConnectionCopiesOnlySelectedDockerTLSMaterial(t *testing.T) {
	root := t.TempDir()
	for _, endpoint := range []string{"docker", "kubernetes"} {
		if err := os.MkdirAll(filepath.Join(root, endpoint), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"ca.pem": "selected-ca", "cert.pem": "selected-cert", "key.pem": "selected-key", "unrelated": "unrelated-secret"} {
		if err := os.WriteFile(filepath.Join(root, "docker", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "kubernetes", "key.pem"), []byte("other-endpoint-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	selected := dockerContextInspection{Name: "selected"}
	selected.Endpoints.Docker = dockerEndpoint{Host: "tcp://docker.example:2376", SkipTLSVerify: true}
	selected.Storage.TLSPath = root
	selected.TLSMaterial.Docker = []string{"ca.pem", "cert.pem", "key.pem", "unrelated", "../kubernetes/key.pem"}
	connection, err := selected.connection()
	if err != nil {
		t.Fatal(err)
	}
	if len(connection.tls) != 3 {
		t.Fatalf("copied %d TLS files", len(connection.tls))
	}
	config, err := (&Builder{}).isolatedDockerConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(config) })
	if err := connection.install(config); err != nil {
		t.Fatal(err)
	}
	files := 0
	if err := filepath.WalkDir(config, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		files++
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), "unrelated-secret") || strings.Contains(string(raw), "other-endpoint-secret") {
			t.Error("copied unrelated credential")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("nonprivate isolated file %s", entry.Name())
		}
		if entry.Name() == "meta.json" {
			var metadata struct {
				Name      string
				Endpoints map[string]dockerEndpoint
			}
			if err := json.Unmarshal(raw, &metadata); err != nil {
				return err
			}
			if metadata.Name != buildContextName || len(metadata.Endpoints) != 1 || metadata.Endpoints["docker"] != selected.Endpoints.Docker {
				t.Errorf("connection metadata changed: %+v", metadata)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files != 5 {
		t.Fatalf("isolated config holds %d files, want config, metadata and three TLS files", files)
	}
	if err := os.Remove(filepath.Join(root, "docker", "key.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := selected.connection(); err == nil {
		t.Fatal("missing declared TLS key silently degraded authentication")
	}
}

func TestDefaultConnectionReadsOnlyCLIReportedEnvironmentTLSFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CERT_PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), []byte("environment-ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	selected := dockerContextInspection{Name: "default"}
	selected.Endpoints.Docker.Host = "tcp://docker.example:2376"
	selected.TLSMaterial.Docker = []string{"ca.pem"}
	connection, err := selected.connection()
	if err != nil {
		t.Fatal(err)
	}
	if len(connection.tls) != 1 || string(connection.tls["ca.pem"]) != "environment-ca" {
		t.Fatal("default connection did not retain environment TLS")
	}
}
