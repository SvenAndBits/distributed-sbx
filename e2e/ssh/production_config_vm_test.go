//go:build sandboxvm

package sshproof

import (
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/hubd/store"
)

func TestProductionSandboxYAML(t *testing.T) {
	t.Run("fleet-does-not-grant-project-egress", func(t *testing.T) {
		encoded, err := productionSandboxYAML(&Project{Fleet: []store.FleetMachineSettings{{Name: "selected-fleet", Endpoint: "host.microsandbox.internal", Port: 2222, CredentialID: "hub-only-credential"}}})
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := sandbox.Decode(encoded)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Network.Allow) != 0 || strings.Contains(string(encoded), "selected-fleet") || strings.Contains(string(encoded), "hub-only-credential") {
			t.Fatal("Fleet fixture settings leaked into project YAML or bypassed Fleet-derived egress")
		}
	})
	t.Run("image-baked-recipe-paths", func(t *testing.T) {
		for _, marker := range []string{"one", "two"} {
			const base = "registry.example.com/production:proof"
			want := "FROM " + base + "\nCOPY companion-checkout-payload /usr/local/share/companion-proof/payload\nCOPY companion-checkout-payload /usr/local/share/companion-proof/marker-" + marker + "\n"
			if got := companionDockerfile(base, marker); got != want {
				t.Fatalf("recipe must copy the checkout payload to stable image paths:\ngot %s\nwant %s", got, want)
			}
		}
	})
	for _, companion := range []bool{false, true} {
		name := "staged-image"
		if companion {
			name = "hub-only-recipe"
		}
		t.Run(name, func(t *testing.T) {
			project := &Project{
				Allow: []string{"runtime.example.com"}, Expose: []string{terraformProjectDir},
				Env: map[string]string{"COMPANION_RUNTIME": "runtime-one"}, Setup: []string{"true"},
			}
			if companion {
				project.HubDockerfile = "FROM production-base\n"
			}
			encoded, err := productionSandboxYAML(project)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := sandbox.Decode(encoded)
			if err != nil {
				t.Fatal(err)
			}
			if companion {
				assertCompanionYAML(t, encoded)
			} else if cfg.Image.IsZero() || cfg.Image.Const() != stagedDefaultImage || cfg.Build != nil {
				t.Fatalf("staged image configuration changed: %+v", cfg)
			}
			if !reflect.DeepEqual(cfg.Harnesses, []string{"claude-code", "opencode"}) || !reflect.DeepEqual(cfg.Secrets.Services, []string{"github"}) || !reflect.DeepEqual(cfg.Network.Allow, project.Allow) || !reflect.DeepEqual(cfg.Host.Expose, project.Expose) || cfg.Env.Vars["COMPANION_RUNTIME"] != "runtime-one" {
				t.Fatalf("fixture configuration omitted required settings: %+v", cfg)
			}
			wantSetup := []string{`test "$SSH_AUTH_SOCK" = /run/distributed-ssh/agent.sock`, "true", "git commit --allow-empty -m 'SSH setup proof' && git verify-commit HEAD"}
			if !reflect.DeepEqual(cfg.Setup, wantSetup) {
				t.Fatalf("setup = %q, want %q", cfg.Setup, wantSetup)
			}
		})
	}
}
