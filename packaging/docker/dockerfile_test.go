package docker_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The hubd image builds with the Go release the project selects: the one
// devbox.json pins and go.mod declares.
func TestHubdImageBuildsWithTheSelectedGoRelease(t *testing.T) {
	raw, err := os.ReadFile("../../devbox.json")
	if err != nil {
		t.Fatal(err)
	}
	// devbox.json carries comments, so the pin is read the way the release
	// workflow reads it rather than decoded as JSON.
	pin := regexp.MustCompile(`"go":\s*"([^"]+)"`).FindSubmatch(raw)
	if pin == nil {
		t.Fatal("devbox.json pins no go package")
	}
	selected := string(pin[1])

	module, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+string(module), "\ngo "+selected+"\n") {
		t.Fatalf("go.mod does not declare go %s, the release devbox.json pins", selected)
	}

	recipe, err := os.ReadFile("hubd.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	from := regexp.MustCompile(`(?m)^FROM --platform=\$BUILDPLATFORM golang:(\S+) AS build$`).FindSubmatch(recipe)
	if from == nil {
		t.Fatal("hubd.Dockerfile has no `FROM --platform=$BUILDPLATFORM golang:<version> AS build` stage")
	}
	if got := string(from[1]); got != selected {
		t.Fatalf("hubd.Dockerfile builds with golang:%s, want golang:%s", got, selected)
	}
}
