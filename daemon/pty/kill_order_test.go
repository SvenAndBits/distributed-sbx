package pty

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestKillForegroundBeforeTerminalLeader(t *testing.T) {
	for _, name := range []string{"End", "readable live identity", "unreadable live identity refuses"} {
		t.Run(name, func(t *testing.T) {
			unreadable := name == "unreadable live identity refuses"
			p, a, err := StartAttached(Spec{
				Argv: []string{"bash", "--noprofile", "--norc", "-i"},
				Env:  []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "PS1=__shell_ready__"}, Cols: 80, Rows: 24,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Error(err)
				}
			})
			defer a.Detach()
			wait := func(marker string) {
				t.Helper()
				var output strings.Builder
				deadline := time.NewTimer(5 * time.Second)
				defer deadline.Stop()
				for !strings.Contains(output.String(), marker) {
					select {
					case event, ok := <-a.Output():
						if !ok {
							t.Fatal("foreground fixture exited before response")
						}
						output.Write(event.Data)
					case <-deadline.C:
						t.Fatalf("foreground fixture did not respond with %q", marker)
					}
				}
			}
			wait("__shell_ready__")
			if _, err := p.Write([]byte("stty -echo; printf '__rea%s__\\n' dy; cat\n")); err != nil {
				t.Fatal(err)
			}
			wait("__ready__")
			if _, err := p.Write([]byte("__cat_ready__\n")); err != nil {
				t.Fatal(err)
			}
			wait("__cat_ready__")
			if name == "End" {
				if err := p.End(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-p.Exited():
				default:
					t.Fatal("End returned before terminal exit")
				}
				return
			}
			p.mu.Lock()
			captured, err := p.freeze(p.cmd.Process.Pid)
			if err != nil {
				p.mu.Unlock()
				t.Fatal(err)
			}
			if len(captured) != 2 {
				p.mu.Unlock()
				t.Fatalf("want shell and cat, got %v", captured)
			}
			root, child := captured[0], captured[1]
			foreground, err := unix.IoctlGetInt(int(p.pty.Fd()), unix.TIOCGPGRP)
			if err != nil || child.Identity.PGID != foreground || foreground == root.PID || child.PPID != root.PID {
				p.mu.Unlock()
				t.Fatalf("fixture lacks separate foreground child group: foreground=%d child=%+v err=%v", foreground, child, err)
			}
			groupSent, childChecked := false, false
			readFailure := errors.New("unreadable process state")
			err = killCapturedWith(captured, func(one Proc) error {
				groupSent = true
				if !childChecked {
					return errors.New("terminal leader killed before foreground identity check")
				}
				return signalRootGroup(one, syscall.SIGKILL)
			}, func(one Proc) error {
				if groupSent {
					return errors.New("foreground identity queried after terminal leader kill")
				}
				state := readProcessState(root.PID)
				if state.Err != nil || state.Dead || !state.Stopped {
					return errors.New("terminal leader must remain alive and stopped during foreground query")
				}
				childChecked = one.PID == child.PID
				return signalIdentityWith(one, syscall.SIGKILL, func(pid int) Identity {
					id := readProcessState(pid)
					if id.Err != nil || id.Dead || !id.Stopped {
						t.Errorf("foreground identity must still be readable and stopped: %+v", id)
					}
					if unreadable {
						id.Err = readFailure
					}
					return id
				})
			})
			if unreadable {
				if resumeErr := resumeEnding(captured); resumeErr != nil {
					t.Error(resumeErr)
				}
			}
			p.mu.Unlock()
			if unreadable {
				var ownership *OwnershipError
				if !errors.As(err, &ownership) || ownership.PID != child.PID || !errors.Is(err, readFailure) || groupSent || !childChecked {
					t.Fatalf("unreadable foreground identity did not refuse before root kill: %v", err)
				}
				// Native refusal must retain both original lifetimes for a later
				// checked close; no signal to the root group was attempted.
				for _, one := range captured {
					now := readProcessState(one.PID)
					if now.Err != nil || now.Dead || now.Birth != one.Identity.Birth {
						t.Fatalf("refusal lost live process %d: %+v", one.PID, now)
					}
				}
				if err := p.End(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err != nil || !groupSent || !childChecked {
					t.Fatalf("foreground-before-leader cleanup: %v", err)
				}
				if err := p.closeWithin(killPatience); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
