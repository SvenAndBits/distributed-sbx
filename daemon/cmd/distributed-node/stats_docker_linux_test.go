package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
)

// dockerProxyHelper is the environment variable that turns this test binary
// into a stand-in docker-proxy: TestMain then runs standInDockerProxy instead
// of the tests.
const dockerProxyHelper = "DISTRIBUTED_TEST_DOCKER_PROXY"

func TestMain(m *testing.M) {
	if os.Getenv(dockerProxyHelper) != "" {
		if err := standInDockerProxy(); err != nil {
			fmt.Fprintln(os.Stderr, err) //nolint:errcheck // the process is ending
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// standInDockerProxy listens on loopback, prints its port, and holds the
// socket until its stdin closes.
func standInDockerProxy() error {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer listener.Close() //nolint:errcheck // the process is ending
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return fmt.Errorf("split %s: %w", listener.Addr(), err)
	}
	if _, err := os.Stdout.WriteString(port + "\n"); err != nil {
		return fmt.Errorf("say the port: %w", err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)

	return nil
}

// A Docker engine that answers with an error status leaves the sample whole:
// the verb exits 0, its stdout is the snapshot with the docker-proxy listener
// in it and unnamed, and its stderr names what Docker did.
func TestTheStatsVerbKeepsItsSampleWhenDockerFails(t *testing.T) {
	// A process whose argv[0] is docker-proxy and whose argv carries
	// -container-ip, so the verb asks Docker to name it.
	proxy := exec.CommandContext(t.Context(), os.Args[0],
		"-container-ip", "172.18.0.2", "-container-port", "80")
	proxy.Args[0] = "docker-proxy"
	proxy.Env = append(os.Environ(), dockerProxyHelper+"=1")
	stdin, err := proxy.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := proxy.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = proxy.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("the stand-in docker-proxy did not say its port: %v", err)
	}
	port, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("the stand-in docker-proxy's port %q: %v", line, err)
	}

	socket := filepath.Join(t.TempDir(), "docker.sock")
	engine, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan struct{}, 1)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked <- struct{}{}
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		}),
		ReadHeaderTimeout: stats.DockerTimeout,
	}
	go func() { _ = server.Serve(engine) }()
	t.Cleanup(func() { _ = server.Close() })

	out, errs := &bytes.Buffer{}, &bytes.Buffer{}
	if err := run(t.Context(), []string{"stats", "--docker-socket", socket}, out, errs); err != nil {
		t.Fatalf("distributed-node stats: %v\n%s", err, errs)
	}
	select {
	case <-asked:
	default:
		t.Fatal("precondition: the verb never asked Docker")
	}

	var snap stats.Snapshot
	if err := json.Unmarshal(out.Bytes(), &snap); err != nil {
		t.Fatalf("the verb's output is not a snapshot: %v\n%s", err, out)
	}
	if snap.CPUs < 1 || snap.Memory <= 0 || len(snap.Processes) == 0 {
		t.Errorf("the sample lost its machine: %d processors, %d bytes, %d processes",
			snap.CPUs, snap.Memory, len(snap.Processes))
	}
	found := false
	for _, one := range snap.Ports {
		if one.PID == proxy.Process.Pid && one.Port == port {
			found = true
			if one.Container != "" {
				t.Errorf("the listener names container %q with Docker failing", one.Container)
			}
		}
	}
	if !found {
		t.Errorf("the stand-in docker-proxy's listener on %d is not among %d sockets", port, len(snap.Ports))
	}
	if !strings.Contains(errs.String(), stats.ErrDockerUnanswered.Error()) || !strings.Contains(errs.String(), "500") {
		t.Errorf("stderr does not name the Docker failure: %q", errs)
	}
}
