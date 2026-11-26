package claudedesktop

import (
	"net/http"
	"testing"
)

// A 424 names the cause the hub sent: the node's message when hubd passed
// it through, else the hub's message whole, never a fixed guess.
func TestConnectRefusalNamesTheImageDefect(t *testing.T) {
	t.Parallel()
	const topic = "tpc_0123456789abcdef"
	for message, want := range map[string]string{
		"start the guest sshd in topic " + topic + `: node returned HTTP 424: {"error":"start guest sshd in topic ` + topic + `: sandbox image has no sshd; install openssh-server in the image"}` + "\n": "the sandbox image of topic " + topic + " cannot run the SSH server: sandbox image has no sshd; install openssh-server in the image",
		"start the guest sshd in topic " + topic + `: node returned HTTP 424: {"error":"start guest sshd in topic ` + topic + `: the image's login user agent is locked for SSH login"}`:                  "the sandbox image of topic " + topic + " cannot run the SSH server: the image's login user agent is locked for SSH login",
		"start the guest sshd in topic " + topic + ": node returned HTTP 424: not json":                                                                                                                   "the sandbox image of topic " + topic + " cannot run the SSH server: start the guest sshd in topic " + topic + ": node returned HTTP 424: not json",
		"the login user is locked": "the sandbox image of topic " + topic + " cannot run the SSH server: the login user is locked",
		"":                         "the sandbox image of topic " + topic + " cannot run the SSH server: the hub named no cause",
	} {
		got := connectRefusal(topic, &HubError{Status: http.StatusFailedDependency, Message: message})
		if got.Error() != want {
			t.Errorf("message %q:\n got  %q\n want %q", message, got, want)
		}
	}
}
