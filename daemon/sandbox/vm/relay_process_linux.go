//go:build linux

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"golang.org/x/sys/unix"
)

const (
	RelayProxyStateDir    = "/run/distributed"
	relayProxyStopBudget  = 5 * time.Second
	relayProxyStartBudget = 10 * time.Second
	relayProxyReadyFD     = 3
)

type relayProxyOwner struct {
	PID     int    `json:"pid"`
	Started string `json:"started"`
	Port    int    `json:"port"`
}

// RunRelayProxy runs the hidden guest supervisor. Only pid/start-time metadata
// touches disk; credentials remain in the supervisor/child exec environment.
func RunRelayProxy(ctx context.Context, action, stateDir, hostsFile string, readyFD int, out io.Writer) error {
	if action == "serve" {
		return serveRelayProxy(ctx, readyFD)
	}
	if action != "start" && action != "stop" && action != "status" {
		return errors.New("relay proxy action must be start, serve, stop or status")
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create relay state directory: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(stateDir, "relay-proxy.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open relay supervisor lock: %w", err)
	}
	defer func() { _ = lock.Close() }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("relay supervisor already active: %w", err)
	}
	file := filepath.Join(stateDir, "relay-proxy.pid")
	if action == "status" {
		owner, err := readRelayOwner(file)
		if err != nil {
			return err
		}
		up := false
		if owner != nil {
			started, err := relayProcessStart(owner.PID)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			up = err == nil && started == owner.Started
		}
		port := 0
		if up {
			port = owner.Port
		}
		if err := json.NewEncoder(out).Encode(protocol.RelayProxyStatus{Up: up, Port: port}); err != nil {
			return fmt.Errorf("write proxy status: %w", err)
		}
		return nil
	}
	// Validate before retiring a healthy owned process, including its leaf key.
	var config RelayProxyConfig
	if action == "start" {
		var err error
		config, err = relayProxyConfig()
		if err != nil {
			return err
		}
		if _, err := NewGuestRelayProxy(config); err != nil {
			return err
		}
	}
	if err := stopRelayProxy(ctx, file); err != nil {
		return err
	}
	if action == "stop" {
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate guest relay executable: %w", err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create relay readiness pipe: %w", err)
	}
	defer func() { _ = reader.Close() }()
	child := exec.Command(executable, "relay-proxy", "serve", "--ready-fd", strconv.Itoa(relayProxyReadyFD)) //nolint:noctx // detached proxy intentionally outlives its supervisor
	child.ExtraFiles = []*os.File{writer}
	child.Env = os.Environ()
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		_ = writer.Close()
		return fmt.Errorf("start guest relay: %w", err)
	}
	_ = writer.Close()
	owned := false
	defer func() {
		if !owned {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	startup, cancelStartup := context.WithTimeout(ctx, relayProxyStartBudget)
	defer cancelStartup()
	stopRead := context.AfterFunc(startup, func() { _ = reader.Close() })
	defer stopRead()
	var status protocol.RelayProxyStatus
	if err := json.NewDecoder(reader).Decode(&status); err != nil {
		return fmt.Errorf("read relay readiness: %w", err)
	}
	if !status.Up {
		return fmt.Errorf("relay_proxy_down: %s", status.Error)
	}
	if err := ReplaceRelayHosts(hostsFile, config); err != nil {
		return err
	}
	started, err := relayProcessStart(child.Process.Pid)
	if err != nil {
		return err
	}
	data, err := json.Marshal(relayProxyOwner{PID: child.Process.Pid, Started: started, Port: status.Port})
	if err != nil {
		return fmt.Errorf("encode relay ownership: %w", err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return fmt.Errorf("record relay ownership: %w", err)
	}
	if err := child.Process.Release(); err != nil {
		return fmt.Errorf("detach guest relay: %w", err)
	}
	owned = true
	if err := json.NewEncoder(out).Encode(status); err != nil {
		return fmt.Errorf("write relay readiness: %w", err)
	}
	return nil
}

func relayProxyConfig() (RelayProxyConfig, error) {
	var config RelayProxyConfig
	decoder := json.NewDecoder(strings.NewReader(os.Getenv(RelayProxyConfigEnv)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return config, errors.New("relay proxy environment is invalid")
	}
	return config, nil
}

func serveRelayProxy(ctx context.Context, readyFD int) error {
	// The supervisor supplies a private startup channel, never a key argument.
	if readyFD != relayProxyReadyFD {
		return errors.New("relay child requires its supervisor readiness pipe")
	}
	ready := os.NewFile(uintptr(readyFD), "relay-ready")
	defer func() { _ = ready.Close() }()
	config, err := relayProxyConfig()
	if err != nil {
		_ = json.NewEncoder(ready).Encode(protocol.RelayProxyStatus{Error: err.Error()})
		return err
	}
	proxy, err := NewGuestRelayProxy(config)
	if err != nil {
		_ = json.NewEncoder(ready).Encode(protocol.RelayProxyStatus{Error: err.Error()})
		return err
	}
	var listeners []net.Listener
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	for _, address := range []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(proxy.Port)), net.JoinHostPort("::1", strconv.Itoa(proxy.Port))} {
		var lc net.ListenConfig
		listener, err := lc.Listen(ctx, "tcp", address)
		if err != nil {
			message := "relay_proxy_listen_failed"
			if errors.Is(err, syscall.EADDRINUSE) {
				message = "relay_proxy_port_conflict"
			}
			failure := fmt.Errorf("%s: %w", message, err)
			_ = json.NewEncoder(ready).Encode(protocol.RelayProxyStatus{Error: failure.Error()})
			return failure
		}
		listeners = append(listeners, listener)
	}
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }, TLSConfig: proxy.TLS}
	defer func() { _ = server.Close() }()
	errorsC := make(chan error, len(listeners))
	for _, listener := range listeners {
		go func() {
			if proxy.TLS != nil {
				errorsC <- server.ServeTLS(listener, "", "")
			} else {
				errorsC <- server.Serve(listener)
			}
		}()
	}
	if err := json.NewEncoder(ready).Encode(protocol.RelayProxyStatus{Up: true, Port: proxy.Port}); err != nil {
		return fmt.Errorf("announce relay readiness: %w", err)
	}
	_ = ready.Close()
	select {
	case <-ctx.Done():
		return nil
	case err := <-errorsC:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve guest relay: %w", err)
	}
}

func readRelayOwner(file string) (*relayProxyOwner, error) {
	data, err := os.ReadFile(file)
	// No pidfile is the first arming, or an already stopped proxy.
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read relay ownership: %w", err)
	}
	var owner relayProxyOwner
	if err := json.Unmarshal(data, &owner); err != nil || owner.PID <= 1 || owner.Started == "" {
		return nil, errors.New("invalid relay ownership record")
	}
	return &owner, nil
}

func relayProcessStart(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", fmt.Errorf("read relay process identity: %w", err)
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return "", errors.New("invalid relay process identity")
	}
	fields := strings.Fields(string(data[end+1:]))
	const startTimeIndex = 19 // /proc stat field22, after pid and parenthesized comm.
	if len(fields) <= startTimeIndex {
		return "", errors.New("incomplete relay process identity")
	}
	return fields[startTimeIndex], nil
}

func stopRelayProxy(ctx context.Context, file string) error {
	owner, err := readRelayOwner(file)
	if err != nil || owner == nil {
		return err
	}
	fd, err := unix.PidfdOpen(owner.PID, 0)
	if err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("open owned relay process: %w", err)
	}
	if err == nil {
		defer func() { _ = unix.Close(fd) }()
		started, readErr := relayProcessStart(owner.PID)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		// A reused PID is another process. The pidfd also prevents a later reuse
		// between checking birth time and sending the signal from changing target.
		if readErr == nil && started == owner.Started {
			if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
				return fmt.Errorf("stop owned relay proxy: %w", err)
			}
			if err := waitRelayProxy(ctx, fd); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(file); err != nil {
		return fmt.Errorf("remove relay ownership: %w", err)
	}
	return nil
}

func waitRelayProxy(ctx context.Context, fd int) error {
	deadline := time.Now().Add(relayProxyStopBudget)
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("stop relay proxy: %w", err)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errors.New("owned relay proxy did not stop before its deadline")
		}
		// Round up to poll's millisecond resolution without shortening the budget.
		timeout := int((remaining + time.Millisecond - 1) / time.Millisecond)
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, timeout)
		// Linux poll is interrupted by signals, including Go's async preemption.
		// Resume only EINTR, retaining the original deadline across interruptions.
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("wait for relay proxy: %w", err)
		}
		if ready == 0 {
			return errors.New("owned relay proxy did not stop before its deadline")
		}
		return nil
	}
}
