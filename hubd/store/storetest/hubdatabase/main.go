// Command hubdatabase creates a hub test database in a directory and prints
// the arguments and environment that start a distributed-hubd verb on it, for
// test launchers that are not Go tests:
//
//	go run ./hubd/store/storetest/hubdatabase <dir>
//
// prints one JSON object, for example
//
//	{"args":["--db","/tmp/x/hub.sqlite","--data-dir","/tmp/x"],"env":{}}
//
// The launcher puts args after the verb and adds env to the process
// environment. The launcher owns dir and removes it.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// output is the JSON object the command prints.
type output struct {
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "hubdatabase:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: hubdatabase <dir>")
	}
	d, err := storetest.Create(args[0])
	if err != nil {
		return fmt.Errorf("create the database: %w", err)
	}
	hubdArgs, hubdEnv := d.Hubd()
	out := output{Args: hubdArgs, Env: map[string]string{}}
	for _, entry := range hubdEnv {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return fmt.Errorf("environment entry %q has no '='", entry)
		}
		out.Env[name] = value
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}
	return nil
}
