package vm

import "testing"

func TestMCPGuestCredentialCannotBeOverridden(t *testing.T) {
	env := GuestEnv("http://node", "", "mcp_topic", "", "", map[string]string{"DISTRIBUTED_MCP_TOKEN": "project"})
	if env["DISTRIBUTED_MCP_TOKEN"] != "mcp_topic" {
		t.Fatalf("env=%v", env)
	}
	env = GuestEnv("http://node", "", "", "", "", map[string]string{"DISTRIBUTED_MCP_TOKEN": "project"})
	if _, ok := env["DISTRIBUTED_MCP_TOKEN"]; ok {
		t.Fatal("kept project credential")
	}
}
