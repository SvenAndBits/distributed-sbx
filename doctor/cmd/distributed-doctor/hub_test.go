package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The `--hub` tier, from the command.
//
// The headline claim of this flag is that the password is never a flag, so it
// is the one that has to be exercised end to end: typed in, carried to the hub,
// and never appearing anywhere it could be read back. Nothing else in the tree
// covers `hubFor`.

// askingHub records what it was sent and answers a login.
func askingHub(t *testing.T) (url string, seen *string) {
	t.Helper()

	var got string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/hub/hello", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hub":"test"}`))
	})
	mux.HandleFunc("POST /api/auth/password", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			w.WriteHeader(http.StatusBadRequest)

			return
		}
		got = asked.Password
		_, _ = w.Write([]byte(`{"token":"tok_x"}`))
	})
	mux.HandleFunc("GET /api/nodes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server.URL, &got
}

// The password comes off standard input and reaches the hub, and appears in
// neither the report nor anything the command printed.
func TestTheHubPasswordIsReadFromStandardInputAndNeverPrinted(t *testing.T) {
	const password = "correct-horse-battery-staple"

	url, seen := askingHub(t)

	var stdout, stderr bytes.Buffer
	if _, err := runWith(t.Context(), testMachine(), []string{"check", "--json", "--hub", url},
		&stdout, &stderr, strings.NewReader(password+"\n")); err != nil {
		t.Fatalf("check --hub: %v (stderr %s)", err, stderr.String())
	}

	if *seen != password {
		t.Errorf("the hub was sent %q, want the password from stdin", *seen)
	}

	// Not in the report, not in the prompt, not in an error.
	for where, text := range map[string]string{"stdout": stdout.String(), "stderr": stderr.String()} {
		if strings.Contains(text, password) {
			t.Errorf("the password is in %s:\n%s", where, text)
		}
	}
}

// Nothing typed is not a password. AskSecret answers "" at EOF, so a run under
// cron with nothing on stdin would otherwise post an empty password, be told it
// was refused, and spend an attempt against the hub's throttle — a wrong
// diagnosis for a missing input.
func TestNoPasswordIsRefusedRatherThanSent(t *testing.T) {
	url, seen := askingHub(t)

	var stdout, stderr bytes.Buffer
	code, err := runWith(t.Context(), testMachine(), []string{"check", "--hub", url},
		&stdout, &stderr, strings.NewReader(""))
	if err == nil {
		t.Fatal("an empty password was accepted")
	}
	if code != exitTrouble {
		t.Errorf("exit %d for a missing password, want %d", code, exitTrouble)
	}
	if !strings.Contains(err.Error(), "requires a password") {
		t.Errorf("the refusal does not say why: %v", err)
	}
	if *seen != "" {
		t.Errorf("an empty password was sent to the hub anyway: %q", *seen)
	}
}

// Without --hub the hub is never asked, and no password is requested.
func TestWithoutTheFlagNoHubIsAsked(t *testing.T) {
	_, seen := askingHub(t)

	var stdout, stderr bytes.Buffer
	if _, err := runWith(t.Context(), testMachine(), []string{"check", "--json"},
		&stdout, &stderr, strings.NewReader("a password nobody asked for\n")); err != nil {
		t.Fatalf("check: %v", err)
	}

	if *seen != "" {
		t.Errorf("a hub was asked without --hub: %q", *seen)
	}
	if stderr.Len() != 0 {
		t.Errorf("something was asked for on stderr: %s", stderr.String())
	}
}
