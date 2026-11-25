package stats

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestADockerProxyNamesItsContainerAddress(t *testing.T) {
	for command, want := range map[string]string{
		"/usr/bin/docker-proxy -proto tcp -host-ip 0.0.0.0 -host-port 18085 -container-ip 172.18.0.2 -container-port 1025 -use-listen-fd": "172.18.0.2",
		"/usr/bin/docker-proxy -proto tcp -host-ip :: -host-port 18085 -container-ip 172.18.0.2 -container-port 1025 -use-listen-fd":      "172.18.0.2",
		"docker-proxy -container-ip 10.0.0.9":                "10.0.0.9",
		"/usr/bin/docker-proxy -proto tcp -host-port 1":      "",
		"/usr/bin/docker-proxy -container-ip":                "",
		"/usr/bin/containerd":                                "",
		"node server.js -container-ip 172.18.0.2":            "",
		"/opt/docker-proxy-wrapper -container-ip 172.18.0.2": "",
		"": "",
	} {
		ip, ok := proxiedIP(command)
		if ip != want || ok != (want != "") {
			t.Errorf("%q: %q, %v; want %q", command, ip, ok, want)
		}
	}
}

// serveDocker answers GET /containers/json on a real unix socket with body and
// status, standing in for the Docker Engine `make ci` cannot reach.
func serveDocker(t *testing.T, status int, body []byte) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/containers/json" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write(body)
		}),
		ReadHeaderTimeout: dockerTestTimeout,
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	return socket
}

// dockerTestTimeout bounds a stuck request in the fixture server.
const dockerTestTimeout = 10 * time.Second

func proxiedSnapshot() Snapshot {
	return Snapshot{
		Processes: []Process{
			{PID: 10, Command: "/usr/bin/docker-proxy -proto tcp -host-ip 0.0.0.0 -host-port 18085 -container-ip 172.18.0.2 -container-port 1025 -use-listen-fd"},
			{PID: 11, Command: "/usr/bin/docker-proxy -proto tcp -host-ip :: -host-port 18085 -container-ip 172.18.0.2 -container-port 1025 -use-listen-fd"},
			{PID: 12, Command: "/usr/bin/docker-proxy -proto tcp -host-ip 0.0.0.0 -host-port 18086 -container-ip 172.17.0.2 -container-port 80 -use-listen-fd"},
			{PID: 13, Command: "/usr/bin/docker-proxy -proto tcp -host-ip 0.0.0.0 -host-port 18087 -container-ip 172.19.0.9 -container-port 80 -use-listen-fd"},
			{PID: 20, Command: "node server.js"},
		},
		Ports: []Port{
			{Protocol: "tcp", Address: "0.0.0.0", Port: 18085, PID: 10},
			{Protocol: "tcp6", Address: "::", Port: 18085, PID: 11},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 18086, PID: 12},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 18087, PID: 13},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 3000, PID: 20},
		},
	}
}

// The recorded body is a real engine's answer for a compose-labelled
// container on its own network and a plain one on the default bridge.
func TestDockerProxyListenersAreNamedByTheirContainer(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "containers.json"))
	if err != nil {
		t.Fatal(err)
	}
	snap := proxiedSnapshot()
	if err := NameContainers(t.Context(), &snap, serveDocker(t, http.StatusOK, body), DockerTimeout); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"mail", "mail", "lpf-plain", "", ""} {
		if got := snap.Ports[i].Container; got != want {
			t.Errorf("port %d (pid %d) names container %q, want %q", snap.Ports[i].Port, snap.Ports[i].PID, got, want)
		}
	}
}

func TestNoDockerMeansNoContainerNames(t *testing.T) {
	snap := proxiedSnapshot()
	if err := NameContainers(t.Context(), &snap, filepath.Join(t.TempDir(), "docker.sock"), DockerTimeout); err != nil {
		t.Fatalf("an absent socket failed the sample: %v", err)
	}
	for _, one := range snap.Ports {
		if one.Container != "" {
			t.Errorf("port %d names container %q with no Docker", one.Port, one.Container)
		}
	}
}

// An IPv6-only network publishes the container's global v6 address as
// docker-proxy's -container-ip.
func TestAnIPv6ContainerAddressIsNamed(t *testing.T) {
	body := []byte(`[{"Names":["/api"],"Labels":{},"NetworkSettings":{"Networks":{"v6":{"IPAddress":"","GlobalIPv6Address":"fd00::2"}}}}]`)
	snap := Snapshot{
		Processes: []Process{{PID: 10, Command: "/usr/bin/docker-proxy -proto tcp6 -host-ip :: -host-port 8080 -container-ip fd00::2 -container-port 80"}},
		Ports:     []Port{{Protocol: "tcp6", Address: "::", Port: 8080, PID: 10}},
	}
	if err := NameContainers(t.Context(), &snap, serveDocker(t, http.StatusOK, body), DockerTimeout); err != nil {
		t.Fatal(err)
	}
	if snap.Ports[0].Container != "api" {
		t.Errorf("the v6 listener names %q, want api", snap.Ports[0].Container)
	}
}

// assertUnnamed fails for a port that names a container.
func assertUnnamed(t *testing.T, snap Snapshot) {
	t.Helper()
	for _, one := range snap.Ports {
		if one.Container != "" {
			t.Errorf("port %d names container %q", one.Port, one.Container)
		}
	}
}

// A socket left behind by an engine that is gone refuses the connection,
// which is no Docker; a socket this user may not connect to is a Docker that
// did not answer.
func TestADeadDockerSocketIsNoDockerAndADeniedOneIsUnanswered(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("precondition: the dead socket is on disk: %v", err)
	}
	snap := proxiedSnapshot()
	if err := NameContainers(t.Context(), &snap, socket, DockerTimeout); err != nil {
		t.Fatalf("a dead engine's socket failed the sample: %v", err)
	}
	assertUnnamed(t, snap)

	if os.Geteuid() == 0 {
		t.Fatal("precondition: root ignores the socket's permissions; run this as a user")
	}
	denied := serveDocker(t, http.StatusOK, []byte(`[]`))
	if err := os.Chmod(denied, 0); err != nil {
		t.Fatal(err)
	}
	snap = proxiedSnapshot()
	if err := NameContainers(t.Context(), &snap, denied, DockerTimeout); !errors.Is(err, ErrDockerUnanswered) {
		t.Errorf("a socket this user may not connect to: err = %v, want ErrDockerUnanswered", err)
	}
	assertUnnamed(t, snap)
}

func TestNoDockerProxyMeansDockerIsNotAsked(t *testing.T) {
	snap := Snapshot{
		Processes: []Process{{PID: 20, Command: "node server.js"}},
		Ports:     []Port{{Protocol: "tcp", Address: "0.0.0.0", Port: 3000, PID: 20}},
	}
	// A socket that fails every request: asking it would fail the call.
	socket := serveDocker(t, http.StatusInternalServerError, nil)
	if err := NameContainers(t.Context(), &snap, socket, DockerTimeout); err != nil {
		t.Fatalf("Docker was asked without a docker-proxy listener: %v", err)
	}
}

func TestADockerErrorStatusIsUnanswered(t *testing.T) {
	snap := proxiedSnapshot()
	socket := serveDocker(t, http.StatusInternalServerError, []byte(`{"message":"boom"}`))
	err := NameContainers(t.Context(), &snap, socket, DockerTimeout)
	if !errors.Is(err, ErrDockerUnanswered) || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want ErrDockerUnanswered naming the status", err)
	}
	assertUnnamed(t, snap)
}

// rawDocker is a real socket whose engine reads each request, writes reply,
// and then either holds the connection open until the test ends, or closes it.
func rawDocker(t *testing.T, reply string, hold bool) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				// Read first: closing on an unread request resets the
				// connection instead of ending the reply.
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err == nil {
					_, _ = conn.Write([]byte(reply))
				}
				if hold {
					<-done
				}
				_ = conn.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
	})

	return socket
}

// hungDocker accepts the connection and never replies.
func hungDocker(t *testing.T) string {
	t.Helper()
	return rawDocker(t, "", true)
}

// partialReply is a 200 whose body stops inside the first container.
const partialReply = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n[{\"Names\":"

// hungDockerTimeout is the deadline the hung engine is given: it never
// answers, so any deadline expires, and a short one keeps the test short.
const hungDockerTimeout = 100 * time.Millisecond

func TestADockerThatDoesNotAnswerInTimeIsUnanswered(t *testing.T) {
	snap := proxiedSnapshot()
	err := NameContainers(t.Context(), &snap, hungDocker(t), hungDockerTimeout)
	if !errors.Is(err, ErrDockerUnanswered) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want ErrDockerUnanswered from the deadline", err)
	}
	assertUnnamed(t, snap)
}

func TestADockerThatStallsMidBodyIsUnanswered(t *testing.T) {
	snap := proxiedSnapshot()
	err := NameContainers(t.Context(), &snap, rawDocker(t, partialReply, true), hungDockerTimeout)
	if !errors.Is(err, ErrDockerUnanswered) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want ErrDockerUnanswered from the deadline", err)
	}
	assertUnnamed(t, snap)
}

func TestADockerThatCutsItsBodyShortIsUnanswered(t *testing.T) {
	snap := proxiedSnapshot()
	err := NameContainers(t.Context(), &snap, rawDocker(t, partialReply, false), DockerTimeout)
	if !errors.Is(err, ErrDockerUnanswered) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want ErrDockerUnanswered from the cut body", err)
	}
	assertUnnamed(t, snap)
}

// An undecodable 2xx body is this code misreading Docker, and a canceled
// context is the caller stopping the verb: neither is Docker's to excuse.
func TestAnUndecodableBodyOrACanceledCallFails(t *testing.T) {
	snap := proxiedSnapshot()
	err := NameContainers(t.Context(), &snap, serveDocker(t, http.StatusOK, []byte(`not json`)), DockerTimeout)
	if err == nil || errors.Is(err, ErrDockerUnanswered) || !strings.Contains(err.Error(), "Docker") {
		t.Errorf("an undecodable body: err = %v, want a failure naming Docker", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	snap = proxiedSnapshot()
	err = NameContainers(ctx, &snap, hungDocker(t), DockerTimeout)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrDockerUnanswered) {
		t.Errorf("a canceled call: err = %v, want the cancellation, not Docker's failure", err)
	}
}
