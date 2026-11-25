package pty

import (
	"reflect"
	"syscall"
	"testing"
)

func TestAbsentCgroupFDLeavesPTYAttributesUnchanged(t *testing.T) {
	live, err := Start(Spec{Argv: []string{"cat"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := live.Close(); err != nil {
			t.Error(err)
		}
	})
	want := &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if !reflect.DeepEqual(live.cmd.SysProcAttr, want) {
		t.Fatalf("PTY attributes = %+v, want %+v", live.cmd.SysProcAttr, want)
	}
}
