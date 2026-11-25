package dockerbuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// A node-owned name, resolved inside each build's isolated context store. The
// registration holds this name rather than a bare Host that loses client TLS.
const buildContextName = "distributed-build"

type dockerEndpoint struct {
	Host          string `json:"Host"`
	SkipTLSVerify bool   `json:"SkipTLSVerify"`
}

type dockerContextInspection struct {
	Name      string
	Endpoints struct {
		Docker dockerEndpoint `json:"docker"`
	}
	TLSMaterial struct {
		Docker []string `json:"docker"`
	}
	Storage struct{ TLSPath string }
}

type dockerConnection struct {
	endpoint dockerEndpoint
	tls      map[string][]byte
}

// currentConnection asks the actual Docker CLI to resolve context/host and TLS
// defaults. Inspection exposes filenames, not private-key bytes. Only Docker's
// three connection files are read, never another endpoint's or context's secrets.
func (b *Builder) currentConnection(ctx context.Context) (dockerConnection, error) {
	var out bytes.Buffer
	inspect := exec.CommandContext(ctx, b.docker(), "context", "inspect", "--format", "{{json .}}")
	inspect.Stdout = &out
	if err := inspect.Run(); err != nil {
		return dockerConnection{}, fmt.Errorf("inspect the selected Docker connection: %w", err)
	}
	var selected dockerContextInspection
	if err := json.Unmarshal(out.Bytes(), &selected); err != nil {
		return dockerConnection{}, errors.New("docker returned invalid context metadata")
	}
	return selected.connection()
}

func (selected dockerContextInspection) connection() (dockerConnection, error) {
	if selected.Name == "" || selected.Endpoints.Docker.Host == "" { // Docker must identify the selected connection.
		return dockerConnection{}, errors.New("docker returned no selected connection")
	}
	connection := dockerConnection{endpoint: selected.Endpoints.Docker, tls: map[string][]byte{}}
	for _, name := range selected.TLSMaterial.Docker {
		switch name {
		case "ca.pem", "cert.pem", "key.pem":
		default:
			continue // Docker only consumes these three TLS files; copy no unrelated secrets.
		}
		var dir string
		if selected.Name == "default" {
			// Docker's default context is in memory. The CLI's TLSMaterial list
			// says which files actually exist in its environment-selected cert dir.
			dir = os.Getenv("DOCKER_CERT_PATH")
			if dir == "" {
				plugins, err := userCLIPlugins()
				if err != nil {
					return dockerConnection{}, err
				}
				dir = filepath.Dir(plugins)
			}
		} else {
			if selected.Storage.TLSPath == "" { // A named context's listed TLS files need their actual store path.
				return dockerConnection{}, errors.New("docker returned no TLS storage path")
			}
			dir = filepath.Join(selected.Storage.TLSPath, "docker")
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return dockerConnection{}, fmt.Errorf("read selected Docker TLS file %s: %w", name, err)
		}
		connection.tls[name] = data
	}
	return connection, nil
}

// install writes Docker CLI's context-store layout: sha256(name), a narrow
// meta.json and only Docker endpoint TLS files. Registry credentials/helpers and
// other endpoint metadata are not part of this schema and cannot be copied.
func (c dockerConnection) install(configDir string) error {
	hash := sha256.Sum256([]byte(buildContextName))
	id := hex.EncodeToString(hash[:])
	metadataDir := filepath.Join(configDir, "contexts", "meta", id)
	if err := os.MkdirAll(metadataDir, 0o700); err != nil {
		return fmt.Errorf("create isolated Docker context: %w", err)
	}
	metadata, err := json.Marshal(struct {
		Name      string                    `json:"Name"`
		Endpoints map[string]dockerEndpoint `json:"Endpoints"`
	}{buildContextName, map[string]dockerEndpoint{"docker": c.endpoint}})
	if err != nil {
		return fmt.Errorf("encode Docker connection: %w", err)
	}
	if err := os.WriteFile(filepath.Join(metadataDir, "meta.json"), metadata, 0o600); err != nil {
		return fmt.Errorf("write isolated Docker context: %w", err)
	}
	for name, data := range c.tls {
		dir := filepath.Join(configDir, "contexts", "tls", id, "docker")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create isolated Docker TLS directory: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return fmt.Errorf("write isolated Docker TLS file: %w", err)
		}
	}
	return nil
}

func (b *Builder) dockerEnviron(configDir string) []string {
	return append(os.Environ(), "DOCKER_CONFIG="+configDir, "BUILDX_CONFIG="+b.buildxState(), "DOCKER_CONTEXT="+buildContextName)
}
