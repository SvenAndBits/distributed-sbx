package vm

import "testing"

func TestGuestVaultEnvironmentIsReservedForTheNode(t *testing.T) {
	env := GuestEnv("http://node", "vlt_topic", "", "xterm", "truecolor", map[string]string{
		"DISTRIBUTED_VAULT_TOKEN": "project-override",
		"DISTRIBUTED_ENDPOINT":    "http://project",
	})
	if env["DISTRIBUTED_VAULT_TOKEN"] != "vlt_topic" || env["DISTRIBUTED_ENDPOINT"] != "http://node" {
		t.Fatal("project declarations overrode node-owned credentials")
	}
	env = GuestEnv("http://node", "", "", "", "", map[string]string{"DISTRIBUTED_VAULT_TOKEN": "project-override"})
	if _, present := env["DISTRIBUTED_VAULT_TOKEN"]; present {
		t.Fatal("absent node credential was replaced by project env")
	}
}
