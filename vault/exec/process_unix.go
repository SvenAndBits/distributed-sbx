//go:build unix

package vaultexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const terminationGrace = 5 * time.Second

type childEvent struct {
	status syscall.WaitStatus
	err    error
}

// waitChild owns reaping. Stop events must be observed as well as direct-child
// exit, independently of descriptors held by descendants. Cmd.Wait cannot do this.
func waitChild(pid int, events chan<- childEvent) {
	for {
		var status syscall.WaitStatus
		_, err := syscall.Wait4(pid, &status, syscall.WUNTRACED, nil)
		// A caught Unix signal interrupts a blocking wait; resume that same wait.
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		events <- childEvent{status, err}
		if err != nil || status.Exited() || status.Signaled() {
			return
		}
	}
}

func runCommand(ctx context.Context, opts Options) (code int, err error) {
	if err := ctx.Err(); err != nil {
		return 1, fmt.Errorf("start command: %w", err)
	}
	parentGroup, err := syscall.Getpgid(os.Getppid())
	if err != nil {
		return 1, fmt.Errorf("read caller process group: %w", err)
	}
	suspendTarget := os.Getpid()
	// A shell-owned job can include pipeline peers. Stop that entire job so the
	// shell can regain control; never stop a caller sharing our process group.
	if group := syscall.Getpgrp(); group != parentGroup {
		suspendTarget = -group
	}
	path := opts.Args[0]
	if !strings.ContainsRune(path, '/') {
		path, err = exec.LookPath(path)
		if err != nil {
			return 1, errors.New("could not find command; check its executable and PATH")
		}
	}
	// This loop owns cancellation and reaping. StartProcess takes only file
	// descriptors; stream copies have their own lifetime after direct-child exit.
	processAttrs := &syscall.SysProcAttr{Setpgid: true}
	streams, err := prepareStreams(opts)
	if err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, streams.close()) }()
	terminal, err := commandTerminal()
	if err != nil {
		return 1, err
	}
	if terminal != nil {
		defer func() { err = errors.Join(err, terminal.restore(), terminal.file.Close()) }()
		foreground, err := terminal.isForeground()
		if err != nil {
			return 1, err
		}
		if foreground {
			processAttrs.Foreground, processAttrs.Ctty = true, terminal.fd
		}
	}
	// The runtime owns job-control signals, including TSTP sent directly to the
	// wrapper. Termination signals arrive through Options.Signals or its context.
	jobs := make(chan os.Signal, 8)
	signal.Notify(jobs, syscall.SIGTSTP, syscall.SIGCONT)
	defer signal.Stop(jobs)
	process, err := os.StartProcess(path, opts.Args, &os.ProcAttr{
		Dir: opts.Dir, Env: opts.Env,
		Files: []*os.File{streams.stdin, streams.stdout, streams.stderr}, Sys: processAttrs,
	})
	if err != nil {
		return 1, errors.New("could not start command; check its executable, permissions and working directory")
	}
	// Wait4 reaps the PID; Release closes Go's process handle, not another wait.
	defer func() { err = errors.Join(err, process.Release()) }()
	if terminal != nil {
		terminal.childGroup = process.Pid
	}
	streams.start()
	if closeErr := streams.closeChildEnds(); closeErr != nil {
		// Defends descriptor cleanup after a successful start: still reap the child.
		err = errors.Join(err, closeErr, signalGroup(process.Pid, syscall.SIGKILL))
	}
	events := make(chan childEvent)
	go waitChild(process.Pid, events)
	var timer *time.Timer
	var deadline <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	done, signals := ctx.Done(), opts.Signals
	cancellationSignal := func() syscall.Signal {
		// The CLI queues the original termination signal before cancelling I/O.
		select {
		case queued, ok := <-signals:
			if ok {
				if original, ok := queued.(syscall.Signal); ok {
					return original
				}
			}
		default:
		}
		return syscall.SIGTERM
	}
	terminate := func(sig syscall.Signal) {
		err = errors.Join(err, signalGroup(process.Pid, sig))
		// A suspended child must be running to execute its termination handler.
		err = errors.Join(err, signalGroup(process.Pid, syscall.SIGCONT))
		if timer == nil {
			timer = time.NewTimer(terminationGrace)
			deadline = timer.C
		}
		done = nil
	}
	resume := func() {
		if terminal != nil {
			err = errors.Join(err, terminal.resume(process.Pid))
		}
		err = errors.Join(err, signalGroup(process.Pid, syscall.SIGCONT))
	}
	control := func(sig syscall.Signal) {
		switch sig {
		case syscall.SIGTSTP:
			// Wait for the child's stop event before suspending the wrapper.
			err = errors.Join(err, signalGroup(process.Pid, syscall.SIGSTOP))
		case syscall.SIGCONT:
			resume()
		default:
			terminate(sig)
		}
	}
	for {
		select {
		case event := <-events:
			if event.err != nil {
				return 1, errors.Join(err, fmt.Errorf("wait for command: %w", event.err), signalGroup(process.Pid, syscall.SIGKILL))
			}
			if event.status.Stopped() {
				if ctx.Err() != nil && timer == nil {
					terminate(cancellationSignal())
				}
				if timer != nil {
					// A terminating command cannot suspend away its cleanup deadline.
					resume()
					continue
				}
				err = errors.Join(err, signalGroup(process.Pid, syscall.SIGSTOP))
				if terminal != nil {
					err = errors.Join(err, terminal.restore())
				}
				// SIGSTOP cannot be caught or ignored. The shell observes this stop
				// and resumes its job with fg/bg (SIGCONT).
				if stopErr := syscall.Kill(suspendTarget, syscall.SIGSTOP); stopErr != nil {
					err = errors.Join(err, stopErr)
				} else {
					// Go can resume this goroutine on another OS thread before the
					// sending thread takes SIGSTOP. The kill syscall returning is
					// not a resume notification: wait for the shell's actual SIGCONT
					// before handing the terminal back or continuing the child.
					for continued := false; !continued; {
						continued = <-jobs == syscall.SIGCONT
					}
				}
				resume()
				continue
			}
			// Kill remaining group members BEFORE waiting for captured stream EOF.
			// The direct child's status is already known, regardless of its writers.
			err = errors.Join(err, signalGroup(process.Pid, syscall.SIGKILL), streams.drain())
			if event.status.Signaled() {
				return 128 + int(event.status.Signal()), err
			}
			return event.status.ExitStatus(), err
		case <-done:
			terminate(cancellationSignal())
		case <-streams.failed:
			// Defends the child lifetime after a lost output sink. Closing the
			// reader releases pipe writes; bounded termination also covers a
			// command that handles EPIPE/SIGPIPE and keeps running. drain retains
			// the copy error, even if direct-child exit wins this select first.
			if timer == nil {
				terminate(syscall.SIGTERM)
			}
		case sig := <-jobs:
			control(sig.(syscall.Signal))
		case sig, ok := <-signals:
			if !ok {
				signals = nil
				continue
			}
			unixSignal, ok := sig.(syscall.Signal)
			// Defends the public caller contract: only Unix signals can be forwarded.
			if !ok {
				err = errors.Join(err, errors.New("cannot forward a non-Unix signal"))
				continue
			}
			control(unixSignal)
		case <-deadline:
			err = errors.Join(err, signalGroup(process.Pid, syscall.SIGKILL))
			deadline = nil
		}
	}
}

func signalGroup(pid int, sig syscall.Signal) error {
	err := syscall.Kill(-pid, sig)
	// The child may have exited between notification and forwarding.
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("signal command process group: %w", err)
	}
	return nil
}
