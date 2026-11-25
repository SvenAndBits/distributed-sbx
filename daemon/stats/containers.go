package stats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strings"
	"syscall"
	"time"
)

// DockerSocket is the managed Docker engine's socket inside a sandboxed
// topic's guest.
const DockerSocket = "/run/docker.sock"

// composeService is the label Docker Compose puts the service name in.
const composeService = "com.docker.compose.service"

// DockerTimeout bounds the one request to the engine: a hung dockerd must not
// stall every sample of the guest.
const DockerTimeout = 3 * time.Second

// ErrDockerUnanswered is a Docker that is there and did not answer: its socket
// refused this user, it did not reply in full within the deadline, it cut its
// reply short, or it replied with an error status. The ports keep no container names, and the caller decides
// whether the rest of its sample survives that.
var ErrDockerUnanswered = errors.New("the Docker engine could not be asked for its containers")

// NameContainers fills Container on every docker-proxy listener in snap: the
// compose service name of the container it forwards to, else the container's
// own name. The container is matched by the `-container-ip` docker-proxy was
// started with against each container's network addresses, from one
// `GET /containers/json` over the engine's socket at socket, given timeout to
// answer.
//
// No socket, or one nothing listens on, is no Docker and no error. A Docker
// that does not answer is ErrDockerUnanswered, with every Container left
// empty. A 2xx body that does not decode, or a canceled ctx, is a failure.
//
// Only the guest's `stats` verb calls it.
func NameContainers(ctx context.Context, snap *Snapshot, socket string, timeout time.Duration) error {
	commands := make(map[int]string, len(snap.Processes))
	for _, one := range snap.Processes {
		commands[one.PID] = one.Command
	}
	wanted := map[int]string{}
	for i, one := range snap.Ports {
		if ip, ok := proxiedIP(commands[one.PID]); ok {
			wanted[i] = ip
		}
	}
	if len(wanted) == 0 {
		return nil
	}

	names, err := containerNames(ctx, socket, timeout)
	if err != nil {
		return err
	}
	for i, ip := range wanted {
		snap.Ports[i].Container = names[ip]
	}

	return nil
}

// proxiedIP reads the container address out of a docker-proxy command line,
// `docker-proxy -proto tcp -host-ip 0.0.0.0 -host-port 8085 -container-ip
// 172.18.0.2 -container-port 1025 …`. Any other command, or a docker-proxy
// without that flag, is not one.
func proxiedIP(command string) (string, bool) {
	argv := strings.Fields(command)
	if len(argv) == 0 || path.Base(argv[0]) != "docker-proxy" {
		return "", false
	}
	for i, arg := range argv[:len(argv)-1] {
		if arg == "-container-ip" {
			return argv[i+1], true
		}
	}

	return "", false
}

// containerNames is every running container's name, by network address.
func containerNames(ctx context.Context, socket string, timeout time.Duration) (map[string]string, error) {
	asked, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	defer client.CloseIdleConnections()

	request, err := http.NewRequestWithContext(asked, http.MethodGet, "http://docker/containers/json", nil)
	if err != nil {
		return nil, fmt.Errorf("asking Docker for its containers: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		// Docker is optional in the guest: the socket exists only while
		// managed Docker is on, and one left behind by an engine that is gone
		// refuses the connection.
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return map[string]string{}, nil
		}
		// Defends the caller: a canceled verb is the caller's to report, not
		// a Docker that did not answer.
		if ctx.Err() != nil {
			return nil, fmt.Errorf("asking Docker for its containers: %w", err)
		}

		return nil, fmt.Errorf("%w: %w", ErrDockerUnanswered, err)
	}
	defer response.Body.Close() //nolint:errcheck // a read body has nothing left to report

	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf("%w: GET /containers/json: %s", ErrDockerUnanswered, response.Status)
	}
	var containers []struct {
		Names           []string          `json:"Names"`
		Labels          map[string]string `json:"Labels"`
		NetworkSettings struct {
			Networks map[string]struct {
				IPAddress         string `json:"IPAddress"`
				GlobalIPv6Address string `json:"GlobalIPv6Address"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := json.NewDecoder(response.Body).Decode(&containers); err != nil {
		// Defends the rest of the sample from Docker's half answers: a body
		// cut off by the deadline, or by the engine closing mid-reply, is a
		// Docker that did not finish answering, not a body this code cannot
		// read.
		if ctx.Err() == nil && (asked.Err() != nil || errors.Is(err, io.ErrUnexpectedEOF)) {
			return nil, fmt.Errorf("%w: %w", ErrDockerUnanswered, err)
		}

		return nil, fmt.Errorf("reading Docker's containers: %w", err)
	}

	names := map[string]string{}
	for _, one := range containers {
		name := one.Labels[composeService]
		if name == "" && len(one.Names) > 0 {
			name = strings.TrimPrefix(one.Names[0], "/")
		}
		for _, network := range one.NetworkSettings.Networks {
			for _, address := range []string{network.IPAddress, network.GlobalIPv6Address} {
				if address != "" {
					names[address] = name
				}
			}
		}
	}

	return names, nil
}
