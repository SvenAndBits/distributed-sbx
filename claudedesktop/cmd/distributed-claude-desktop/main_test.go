package main

import (
	"bytes"
	"strings"
	"testing"
)

// The doctor compares the components' version lines, so the helper prints the
// bare version, as the daemons do.
func TestVersionPrintsTheBareVersion(t *testing.T) {
	var out bytes.Buffer
	command := newCommand(strings.NewReader(""), &out, &out)
	command.SetArgs([]string{"--version"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), version+"\n"; got != want {
		t.Fatalf("--version printed %q, want %q", got, want)
	}
}
