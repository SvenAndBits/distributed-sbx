package dockerbuild

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The isolated config holds exactly what its doc says: no credential without
// one, and with one, a 0600 config.json binding the pair to its exact host —
// never anything else. Either way it points the CLI at the operator's own
// plugin directory, which is the one thing the config it stands in for held
// that a build cannot do without.
func TestTheIsolatedConfigHoldsExactlyTheGivenCredentials(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", "/operators/docker")

	b := &Builder{}
	empty, err := b.isolatedDockerConfig(nil)
	if err != nil {
		t.Fatalf("without a credential: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(empty) })
	raw, err := os.ReadFile(filepath.Join(empty, "config.json"))
	if err != nil {
		t.Fatalf("read the credential-less config: %v", err)
	}
	var bare struct {
		Auths      map[string]any `json:"auths"`
		PluginDirs []string       `json:"cliPluginsExtraDirs"`
	}
	if err := json.Unmarshal(raw, &bare); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(bare.Auths) != 0 {
		t.Fatalf("credential-less config holds auths %v", bare.Auths)
	}
	if len(bare.PluginDirs) != 1 || bare.PluginDirs[0] != "/operators/docker/cli-plugins" {
		t.Fatalf("plugin dirs = %v, want the operator's own", bare.PluginDirs)
	}

	// Without DOCKER_CONFIG the plugins are under the daemon's home, which is
	// where Docker Desktop puts them on the Mac this exists for.
	t.Setenv("DOCKER_CONFIG", "")
	t.Setenv("HOME", "/operators/home")
	plugins, err := userCLIPlugins()
	if err != nil || plugins != "/operators/home/.docker/cli-plugins" {
		t.Fatalf("plugins under the home = %q, err %v", plugins, err)
	}

	dir, err := b.isolatedDockerConfig([]Auth{
		{Host: "dhi.io", Username: "docker-user", Token: "dckr_pat_x"},
		{Host: "docker.io", Username: "hub-user", Token: "dckr_pat_hub"},
	})
	if err != nil {
		t.Fatalf("with a credential: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	configPath := filepath.Join(dir, "config.json")
	info, err := os.Stat(configPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config.json mode = %v, err %v, want 0600", info, err)
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var config struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(config.Auths) != 2 {
		t.Fatalf("auths = %v, want exactly the two hosts", config.Auths)
	}
	decoded, err := base64.StdEncoding.DecodeString(config.Auths["dhi.io"].Auth)
	if err != nil || string(decoded) != "docker-user:dckr_pat_x" {
		t.Fatalf("dhi.io auth = %q, err %v", decoded, err)
	}
	// Docker Hub is filed under the key BuildKit's auth provider actually
	// reads, not under the host: a `docker.io` entry is silently ignored and
	// the pull runs anonymously.
	if _, under := config.Auths["docker.io"]; under {
		t.Fatal("the Hub credential is filed under docker.io, where BuildKit never looks")
	}
	decoded, err = base64.StdEncoding.DecodeString(config.Auths[dockerHubAuthKey].Auth)
	if err != nil || string(decoded) != "hub-user:dckr_pat_hub" {
		t.Fatalf("Hub auth = %q, err %v", decoded, err)
	}
}

// A FROM line may spell Docker Hub by any of its names; BuildKit reads the
// credential under one key and no other.
func TestDockerHubNamesShareOneAuthKey(t *testing.T) {
	for _, host := range []string{"docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com"} {
		if got := authKey(host); got != dockerHubAuthKey {
			t.Errorf("authKey(%q) = %q, want %q", host, got, dockerHubAuthKey)
		}
	}
	if got := authKey("europe-docker.pkg.dev"); got != "europe-docker.pkg.dev" {
		t.Errorf("authKey(other) = %q", got)
	}
}
