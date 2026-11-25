//go:build sandboxvm

package sshproof

import (
	"fmt"

	"go.yaml.in/yaml/v4"
)

func productionSandboxYAML(project *Project) ([]byte, error) {
	configuration := struct {
		Image string `yaml:"image,omitempty"`
		Build *struct {
			Dockerfile string `yaml:"dockerfile"`
		} `yaml:"build,omitempty"`
		Harnesses []string `yaml:"harnesses"`
		Secrets   struct {
			Services []string `yaml:"services"`
		} `yaml:"secrets"`
		Network struct {
			Allow []string `yaml:"allow,omitempty"`
		} `yaml:"network,omitempty"`
		Host struct {
			Expose []string `yaml:"expose,omitempty"`
		} `yaml:"host,omitempty"`
		Env struct {
			Vars map[string]string `yaml:"vars,omitempty"`
		} `yaml:"env,omitempty"`
		Setup []string `yaml:"setup"`
	}{Image: stagedDefaultImage, Harnesses: []string{"claude-code", "opencode"}}
	configuration.Secrets.Services = []string{"github"}
	configuration.Setup = []string{`test "$SSH_AUTH_SOCK" = /run/distributed-ssh/agent.sock`}
	if project != nil {
		configuration.Network.Allow = project.Allow
		configuration.Host.Expose = project.Expose
		configuration.Env.Vars = project.Env
		configuration.Setup = append(configuration.Setup, project.Setup...)
		if project.HubDockerfile != "" { // Build-only configuration must omit the image expression.
			configuration.Image = ""
			configuration.Build = &struct {
				Dockerfile string `yaml:"dockerfile"`
			}{Dockerfile: companionRecipePath}
		}
	}
	configuration.Setup = append(configuration.Setup, "git commit --allow-empty -m 'SSH setup proof' && git verify-commit HEAD")
	encoded, err := yaml.Marshal(configuration)
	if err != nil {
		return nil, fmt.Errorf("encode production sandbox configuration: %w", err)
	}
	return encoded, nil
}
