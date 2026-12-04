package main

import (
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
)

// The node's own sshd is hidden from the topic's port list under both process
// titles OpenSSH gives its listener; an application on the same port, and the
// node sshd's other ports, stay visible.
func TestPortListHidesTheNodeGuestSSHD(t *testing.T) {
	t.Parallel()
	config := vm.GuestSSHDDir + "/sshd_config"
	snapshot := stats.Snapshot{
		Processes: []stats.Process{
			{PID: 10, Command: "/usr/sbin/sshd -D -e -f " + config},
			{PID: 11, Command: "sshd: /usr/sbin/sshd -D -e -f " + config + " [listener] 0 of 10-100 startups"},
			{PID: 12, Command: "python3 -m http.server 29022"},
			{PID: 13, Command: "/usr/sbin/sshd -D"},
		},
		Ports: []stats.Port{
			{Protocol: "tcp", Address: "127.0.0.1", Port: vm.GuestSSHDPort, PID: 10},
			{Protocol: "tcp", Address: "127.0.0.1", Port: vm.GuestSSHDPort, PID: 11},
			{Protocol: "tcp", Address: "0.0.0.0", Port: vm.GuestSSHDPort, PID: 12},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 22, PID: 13},
			{Protocol: "tcp", Address: "127.0.0.1", Port: 3000, PID: 10},
		},
	}
	hideNodeGuestListeners(&snapshot)
	var visible []int
	for _, port := range snapshot.Ports {
		visible = append(visible, port.PID*100000+port.Port)
	}
	want := []int{12*100000 + vm.GuestSSHDPort, 13*100000 + 22, 10*100000 + 3000}
	if !slices.Equal(visible, want) {
		t.Fatalf("visible ports (pid*100000+port) = %v, want %v", visible, want)
	}
}
