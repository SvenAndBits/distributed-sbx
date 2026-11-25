//go:build linux || darwin

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"testing"
)

func TestDaemonEnvironmentChild(t *testing.T) {
	// Only the explicitly selected subprocess performs this filesystem probe.
	if os.Getenv("DISTRIBUTED_E2E_ENV_CHILD") != "1" {
		return
	}
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)
	values := map[string]string{}
	for _, name := range []string{"HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DISTRIBUTED_SHARE_DIR", "DISTRIBUTED_OPENCODE_INSTALL_CONFIG_DIR", "DISTRIBUTED_PROOF_CREDENTIAL", "PATH", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_DB"} {
		values[name] = os.Getenv(name)
		if name == "HOME" || name == "CLAUDE_CONFIG_DIR" || name == "XDG_CONFIG_HOME" || name == "XDG_DATA_HOME" || name == "XDG_STATE_HOME" || name == "XDG_CACHE_HOME" || name == "OPENCODE_CONFIG_DIR" {
			// Native overrides are absent unless the fixture explicitly supplied one.
			if values[name] == "" {
				continue
			}
			if err := os.MkdirAll(values[name], 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(values[name], "sentinel"), []byte("child"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	data, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("environment %s\n", data)
	<-interrupt
}

func TestDaemonEnvironmentIsolatesInheritedHostPaths(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	host := t.TempDir()
	names := []string{"HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DISTRIBUTED_SHARE_DIR", "OPENCODE_CONFIG_DIR"}
	for _, name := range names {
		dir := filepath.Join(host, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sentinel"), []byte("host"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(name, dir)
	}
	for _, name := range []string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_DB"} {
		t.Setenv(name, filepath.Join(host, name))
	}
	t.Setenv("DISTRIBUTED_PROOF_CREDENTIAL", "fixture-credential")
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprintf("custom=%t", custom), func(t *testing.T) {
			home := t.TempDir()
			wantShare, err := filepath.Abs(filepath.Join("..", "bin", "share", "distributed"))
			if err != nil {
				t.Fatal(err)
			}
			env := []string{"DISTRIBUTED_E2E_ENV_CHILD=1"}
			wantConfig := filepath.Join(home, "config")
			wantPath := os.Getenv("PATH")
			wantNativeConfig := ""
			wantInstallConfig := filepath.Join(home, "config", "opencode")
			if custom {
				wantConfig = filepath.Join(home, "custom-config")
				wantShare = filepath.Join(home, "custom-share")
				wantPath = filepath.Join(home, "custom-bin")
				wantNativeConfig = filepath.Join(home, "native-config")
				wantInstallConfig = wantNativeConfig
				env = append(env, "XDG_CONFIG_HOME="+wantConfig, "DISTRIBUTED_SHARE_DIR="+wantShare, "PATH="+wantPath, "OPENCODE_CONFIG_DIR="+wantNativeConfig, "DISTRIBUTED_OPENCODE_INSTALL_CONFIG_DIR="+wantInstallConfig)
			}
			said, stop, _ := daemonWithOutput(t, home, binary, regexp.MustCompile(`environment (\{[^\n]+\})`), env, "-test.run=^TestDaemonEnvironmentChild$")
			stop()
			var got map[string]string
			if err := json.Unmarshal([]byte(said), &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"HOME": home, "CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude"), "XDG_CONFIG_HOME": wantConfig, "XDG_DATA_HOME": filepath.Join(home, "data"), "XDG_STATE_HOME": filepath.Join(home, "state"), "XDG_CACHE_HOME": filepath.Join(home, "cache"), "DISTRIBUTED_SHARE_DIR": wantShare, "DISTRIBUTED_PROOF_CREDENTIAL": "fixture-credential", "PATH": wantPath, "OPENCODE_CONFIG_DIR": wantNativeConfig, "OPENCODE_CONFIG": "", "OPENCODE_CONFIG_CONTENT": "", "OPENCODE_DB": ""}
			for name, value := range want {
				if got[name] != value {
					t.Errorf("%s = %q, want %q", name, got[name], value)
				}
			}
			if got["DISTRIBUTED_OPENCODE_INSTALL_CONFIG_DIR"] != wantInstallConfig {
				t.Fatal("node installer target is not the private native config directory")
			}
			for _, name := range names {
				data, err := os.ReadFile(filepath.Join(host, name, "sentinel"))
				if err != nil || string(data) != "host" {
					t.Fatalf("host %s sentinel changed: %q, %v", name, data, err)
				}
				if name != "DISTRIBUTED_SHARE_DIR" && want[name] != "" {
					data, err := os.ReadFile(filepath.Join(want[name], "sentinel"))
					if err != nil || string(data) != "child" {
						t.Fatalf("private %s sentinel was not written: %q, %v", name, data, err)
					}
				}
			}
		})
	}
}
