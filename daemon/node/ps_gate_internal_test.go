package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
)

// psGate puts a ps wrapper first on this test process's PATH. Terminal
// cleanup reads the process table with ps before it signals anything, so the
// wrapper is a real boundary inside pty.Process.End: it can hold the first
// read until the test releases it, or fail every read. Otherwise it runs the
// real ps with the same arguments.
type psGate struct {
	dir string
}

func gatePS(t *testing.T) *psGate {
	t.Helper()
	real, err := exec.LookPath("ps")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ -e " + strconv.Quote(filepath.Join(dir, "fail")) + " ]; then echo 'ps: controlled failure' >&2; exit 1; fi\n" +
		"if [ -p " + strconv.Quote(filepath.Join(dir, "entered")) + " ] && mkdir " + strconv.Quote(filepath.Join(dir, "held")) + " 2>/dev/null; then\n" +
		"  echo entered > " + strconv.Quote(filepath.Join(dir, "entered")) + "\n" +
		"  read -r _ < " + strconv.Quote(filepath.Join(dir, "release")) + "\n" +
		"fi\n" +
		"exec " + strconv.Quote(real) + " \"$@\"\n"
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &psGate{dir: dir}
}

// hold makes the next ps call wait. entered closes once that call is waiting;
// release lets it run the real ps and may be called more than once.
func (g *psGate) hold(t *testing.T) (entered <-chan struct{}, release func()) {
	t.Helper()
	for _, name := range []string{"entered", "release"} {
		if err := syscall.Mkfifo(filepath.Join(g.dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Read-write opens do not wait for the other end, on either FIFO.
	reader, err := os.OpenFile(filepath.Join(g.dir, "entered"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(filepath.Join(g.dir, "release"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	signalled := make(chan struct{})
	go func() {
		buf := make([]byte, len("entered\n"))
		if _, err := reader.Read(buf); err == nil {
			close(signalled)
		}
	}()
	release = sync.OnceFunc(func() {
		if _, err := writer.WriteString("release\n"); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(func() {
		release()
		_ = reader.Close()
		_ = writer.Close()
	})
	return signalled, release
}

// fail makes every ps call fail until restore runs.
func (g *psGate) fail(t *testing.T) (restore func()) {
	t.Helper()
	path := filepath.Join(g.dir, "fail")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	}
}
