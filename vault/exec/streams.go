package vaultexec

import (
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sync"
	"syscall"
	"time"
)

type streamCopy struct {
	child  *os.File
	parent *os.File
	copy   func() error
	done   chan error
}

// commandStreams keeps child descriptors separate from caller-owned readers and
// writers, so waiting for the direct child never waits for descendant stream EOF.
type commandStreams struct {
	input   *streamCopy
	outputs []*streamCopy
	stdin   *os.File
	stdout  *os.File
	stderr  *os.File
	null    *os.File
	failed  chan struct{}
}

func prepareStreams(opts Options) (streams *commandStreams, err error) {
	streams = &commandStreams{}
	defer func() {
		if err != nil {
			err = errors.Join(err, streams.close())
		}
	}()
	streams.stdin, _ = opts.Stdin.(*os.File)
	streams.stdout, _ = opts.Stdout.(*os.File)
	streams.stderr, _ = opts.Stderr.(*os.File)
	if _, file := opts.Stdin.(*os.File); opts.Stdin != nil && !file {
		read, write, err := os.Pipe()
		if err != nil {
			return streams, fmt.Errorf("create command stdin pipe: %w", err)
		}
		streams.stdin = read
		streams.input = &streamCopy{child: read, parent: write, done: make(chan error, 1)}
		streams.input.copy = func() error {
			_, copyErr := io.Copy(write, opts.Stdin)
			closeErr := closeStreamFile(write)
			// The child may finish without consuming all caller input.
			if errors.Is(copyErr, syscall.EPIPE) || errors.Is(copyErr, os.ErrClosed) {
				copyErr = nil
			}
			if copyErr != nil {
				copyErr = errors.New("copy command stdin")
			}
			return errors.Join(copyErr, closeErr)
		}
	}
	// Serialize captured writes even when both streams share a bytes.Buffer.
	var outputMu sync.Mutex
	for _, output := range []struct {
		name   string
		writer io.Writer
		set    func(*os.File)
	}{
		{"stdout", opts.Stdout, func(file *os.File) { streams.stdout = file }},
		{"stderr", opts.Stderr, func(file *os.File) { streams.stderr = file }},
	} {
		// A shared comparable writer receives one ordered stream, just as two
		// descriptors pointing at the same file do (including bytes.Buffer).
		if output.name == "stderr" && opts.Stdout != nil && reflect.ValueOf(opts.Stdout).Comparable() && opts.Stdout == opts.Stderr {
			streams.stderr = streams.stdout
			continue
		}
		if _, file := output.writer.(*os.File); output.writer == nil || file {
			continue
		}
		read, write, err := os.Pipe()
		if err != nil {
			return streams, fmt.Errorf("create command %s pipe: %w", output.name, err)
		}
		output.set(write)
		streams.outputs = append(streams.outputs, &streamCopy{child: write, parent: read, done: make(chan error, 1), copy: func() (err error) {
			// Defends the producer from a pipe with an open reader nobody drains.
			// A caller's writer can fail while the child is still writing to it.
			defer func() { err = errors.Join(err, closeStreamFile(read)) }()
			if _, err := io.Copy(lockedOutput{&outputMu, output.writer}, read); err != nil {
				return fmt.Errorf("copy command %s failed", output.name)
			}
			return nil
		}})
	}
	// Nil streams have the same /dev/null semantics as os/exec, not closed FDs.
	if streams.stdin == nil || streams.stdout == nil || streams.stderr == nil {
		streams.null, err = os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			return streams, fmt.Errorf("open null command stream: %w", err)
		}
		for _, target := range []**os.File{&streams.stdin, &streams.stdout, &streams.stderr} {
			if *target == nil {
				*target = streams.null
			}
		}
	}
	// Each output copy reports at most one failure. Notifications never block a
	// copy finishing after the process loop has already observed child exit.
	streams.failed = make(chan struct{}, len(streams.outputs))
	return streams, nil
}

type lockedOutput struct {
	mu     *sync.Mutex
	writer io.Writer
}

func (w lockedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.writer.Write(p)
	if err != nil {
		return n, errors.New("write captured command output")
	}
	return n, nil
}

func (s *commandStreams) start() {
	if s.input != nil {
		go func() { s.input.done <- s.input.copy() }()
	}
	for _, output := range s.outputs {
		go func() {
			err := output.copy()
			output.done <- err
			if err != nil {
				s.failed <- struct{}{}
			}
		}()
	}
}

func (s *commandStreams) closeChildEnds() error {
	var err error
	if s.null != nil {
		err = closeStreamFile(s.null)
	}
	if s.input != nil {
		err = errors.Join(err, closeStreamFile(s.input.child))
	}
	for _, output := range s.outputs {
		err = errors.Join(err, closeStreamFile(output.child))
	}
	return err
}

func (s *commandStreams) drain() error {
	var err error
	if s.input != nil {
		err = closeStreamFile(s.input.parent)
		// Arbitrary caller Readers are not ours to close. Stop writing to the
		// child, and collect an input-copy error if the Reader has already returned.
		select {
		case inputErr := <-s.input.done:
			err = errors.Join(err, inputErr)
		default:
		}
	}
	timer := time.NewTimer(terminationGrace)
	defer timer.Stop()
	for index, output := range s.outputs {
		select {
		case copyErr := <-output.done:
			err = errors.Join(err, copyErr)
		case <-timer.C:
			// Defends capture from descendants that explicitly escaped the process
			// group while retaining descriptors. Same-group children were killed
			// before drain; their buffered output is read through EOF normally.
			err = errors.Join(err, errors.New("command output remained open after process-group cleanup"))
			for _, pending := range s.outputs[index:] {
				err = errors.Join(err, closeStreamFile(pending.parent))
			}
			for _, pending := range s.outputs[index:] {
				err = errors.Join(err, <-pending.done)
			}
			return err
		}
	}
	return err
}

func (s *commandStreams) close() error {
	err := s.closeChildEnds()
	if s.input != nil {
		err = errors.Join(err, closeStreamFile(s.input.parent))
	}
	for _, output := range s.outputs {
		err = errors.Join(err, closeStreamFile(output.parent))
	}
	return err
}

func closeStreamFile(file *os.File) error {
	err := file.Close()
	// Copy completion, bounded drain and startup rollback share these owned ends.
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("close command stream: %w", err)
	}
	return nil
}
