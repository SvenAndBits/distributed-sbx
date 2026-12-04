package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The `update` verb's own contract. The engine is tested against the fixture
// in doctor/apply_test.go; a command test that let an update run on whatever
// machine the suite is on would be a test that moves the developer's machine.

// Who agrees: --yes agrees, a terminal is asked, and nobody else is taken for
// a yes.
func TestUpdateIsAgreedToByYesOrAPerson(t *testing.T) {
	if confirm := planConfirmer(false, false, strings.NewReader("y\n"), &bytes.Buffer{}); confirm != nil {
		t.Error("a pipe was taken for a person who can be asked")
	}

	if confirm := planConfirmer(true, false, strings.NewReader(""), &bytes.Buffer{}); confirm == nil ||
		!confirm(doctor.Plan{}) {
		t.Error("--yes did not agree to the update")
	}

	// A terminal is asked; what it is asked with is ask's, drawn by huh.
	if confirm := planConfirmer(false, true, strings.NewReader(""), &bytes.Buffer{}); confirm == nil {
		t.Error("a person at a terminal is not asked")
	}
}

// staleNode is a machine in a temporary directory with a .deb node one release
// behind the one GitHub names, and what it was asked to run. GitHub is a
// loopback server that describes release v7.2.0 and nothing else: a request
// for one of the release's files fails the test, since no test here agrees to
// a download.
func staleNode(t *testing.T) (doctor.Machine, *[]string) {
	t.Helper()

	root := t.TempDir()
	home := filepath.Join(root, "home", "operator")
	node := filepath.Join(root, "usr", "bin", "distributed-node")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(node), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(node, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	answers := map[string]string{
		node + " --version": "7.1.0",
		"dpkg -S " + node:   "distributed-node: " + node,
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/SvenAndBits/distributed-sbx/releases/tags/v7.2.0" {
			t.Errorf("GitHub was asked for %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)

			return
		}
		_, _ = io.WriteString(w, `{"tag_name":"v7.2.0","assets":[{"name":"distributed-node_7.2.0_amd64.deb","size":1}]}`)
	}))
	t.Cleanup(github.Close)
	var asked []string
	run := func(_ context.Context, name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		asked = append(asked, line)
		if said, ok := answers[line]; ok {
			return said, nil
		}

		// Not an empty success: what nobody arranged fails, as a missing
		// program would, and the checks report it as they would.
		return "", fmt.Errorf("nothing arranged an answer for %q", line)
	}
	uid := 1000
	terminal := false

	return doctor.Machine{
		Host:   setup.Host{Root: root, Home: home, GOOS: "linux", Euid: &uid, Run: run},
		GitHub: github.URL,
		Interact: func(ctx context.Context, _ io.Reader, _ io.Writer, name string, args ...string) (string, error) {
			return run(ctx, name, args...)
		},
		Terminal: &terminal,
		Look:     func(string) (string, error) { return "", os.ErrNotExist },
		Arch:     "amd64",
	}, &asked
}

// With nobody to agree, update prints what it would do where a person reads
// it, changes nothing, and exits as check would on the machine as it is.
func TestAnUnattendedUpdateSaysWhatItWouldDoAndChangesNothing(t *testing.T) {
	m, asked := staleNode(t)
	var stdout, stderr bytes.Buffer

	code, err := runWith(t.Context(), m, []string{"update", "--json", "--release", "v7.2.0"},
		&stdout, &stderr, strings.NewReader(""))
	if err != nil {
		t.Fatalf("update: %v (stderr %s)", err, stderr.String())
	}

	var updated doctor.Updated
	decoder := json.NewDecoder(&stdout)
	if err := decoder.Decode(&updated); err != nil {
		t.Fatalf("the document is not JSON: %v", err)
	}
	if decoder.More() {
		t.Error("more than one document on stdout")
	}
	if updated.Done == nil || len(updated.Done) != 0 {
		t.Errorf("done is %#v, want an empty list", updated.Done)
	}
	if !updated.Plan.Changes() {
		t.Fatal("the plan moves nothing, so nothing here is tested")
	}
	if len(updated.After.Results) == 0 {
		t.Fatal("no check ran, so there is nothing to conclude from")
	}
	if !strings.HasPrefix(stderr.String(), "Would update 7.1.0 → 7.2.0\n") {
		t.Errorf("the plan is not what would be done:\n%s", stderr.String())
	}
	for _, line := range *asked {
		if strings.Contains(line, "apt-get") {
			t.Errorf("something was installed without a yes: %s", line)
		}
	}

	want := map[doctor.Status]int{doctor.Pass: 0, doctor.Warn: 1, doctor.Fail: 2}[updated.After.Worst()]
	if code != want {
		t.Errorf("exit %d for an afterwards whose worst is %s, want %d", code, updated.After.Worst(), want)
	}
}

// A doctor handed over to does not print the plan again: the operator read it
// from the doctor that handed over.
func TestADoctorHandedOverToPrintsNoPlan(t *testing.T) {
	m, _ := staleNode(t)
	var stdout, stderr bytes.Buffer

	if _, err := runWith(t.Context(), m, []string{"update", "--handed-over", "--release", "v7.2.0"},
		&stdout, &stderr, strings.NewReader("")); err != nil {
		t.Fatalf("update: %v (stderr %s)", err, stderr.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), "7.1.0 → 7.2.0") {
		t.Errorf("the plan was printed again:\n%s%s", stdout.String(), stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "\n  node  7.1.0") {
		t.Errorf("the report does not follow on:\n%s", stdout.String())
	}
}

// managedHubd is a machine with nothing installed but a hub daemon container
// the doctor manages, at 7.1.0, and release v7.2.0.
func managedHubd(t *testing.T) (doctor.Machine, *[]string) {
	t.Helper()

	m, asked := staleNode(t)
	described := `[{"Id":"0123456789abcdef","Name":"/distributed-hubd","Image":"sha256:old","State":{"Running":true},` +
		`"Config":{"Image":"ghcr.io/svenandbits/distributed-sbx/distributed-hubd:7.1.0",` +
		`"Labels":{"io.github.svenandbits.distributed-sbx.managed":"hubd","org.opencontainers.image.version":"7.1.0"}},` +
		`"HostConfig":{"NetworkMode":"default"}}]`
	answers := map[string]string{
		"docker ps --all --no-trunc --format {{.ID}}":      "abc",
		"docker inspect --type container abc":              described,
		"docker inspect --type container distributed-hubd": described,
		"docker image inspect sha256:old":                  `[{"Config":{}}]`,
	}
	run := m.Host.Run
	m.Host.Run = func(ctx context.Context, name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		if said, ok := answers[line]; ok {
			*asked = append(*asked, line)
			return said, nil
		}

		return run(ctx, name, args...)
	}
	// Only Docker is on the PATH: the node of staleNode is taken away.
	if err := os.Remove(filepath.Join(m.Host.Root, "usr", "bin", "distributed-node")); err != nil {
		t.Fatal(err)
	}
	m.Look = func(name string) (string, error) {
		if name == "docker" {
			return "/usr/bin/docker", nil
		}

		return "", os.ErrNotExist
	}

	return m, asked
}

// A doctor handed over to moves containers only when the doctor before it
// said the plan agreed to named them, and says what it left otherwise.
func TestAHandedOverDoctorMovesContainersOnlyWhenTheAgreedPlanNamedThem(t *testing.T) {
	for _, agreed := range []bool{false, true} {
		m, asked := managedHubd(t)
		var stdout, stderr bytes.Buffer
		args := []string{"update", "--handed-over", "--yes", "--release", "v7.2.0"}
		if agreed {
			args = append(args, "--with-containers")
		}

		if _, err := runWith(t.Context(), m, args, &stdout, &stderr, strings.NewReader("")); err != nil {
			t.Fatalf("update: %v (stderr %s)", err, stderr.String())
		}

		pulled := false
		for _, line := range *asked {
			if strings.HasPrefix(line, "docker pull ") {
				pulled = true
			}
		}
		said := strings.Contains(stdout.String(), "Run distributed-doctor update again to recreate distributed-hubd")
		if pulled != agreed || said == agreed {
			t.Errorf("with the containers agreed %v: pulled %v, said to run again %v\n%s", agreed, pulled, said, stdout.String())
		}
	}
}
