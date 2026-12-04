package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const jsonAnnotation = "distributed-json"

type output struct {
	stdout io.Writer
	json   bool
	wrote  bool
}

func (o *output) write(value any) error {
	o.wrote = true
	if err := json.NewEncoder(o.stdout).Encode(value); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

func (o *output) human() io.Writer {
	if o.json {
		return io.Discard
	}
	return o.stdout
}

func jsonCommand(cmd *cobra.Command) *cobra.Command {
	cmd.Annotations = map[string]string{jsonAnnotation: "true"}
	return cmd
}

// noJSONCommand is the other explicit policy: a verb whose stdout belongs to
// another program's contract rather than to `--json`. The guest wrapper's stdout
// is the harness's own PTY. `stats` is the other, and the one that shows
// what the policy is really about: its stdout is always a JSON document,
// because the node parses it out of a guest shell, so there is no flag to ask
// for one. Neither parses `--json`.
func noJSONCommand(cmd *cobra.Command) *cobra.Command {
	cmd.Annotations = map[string]string{jsonAnnotation: "false"}
	return cmd
}

type renderedError struct{ error }

func requestedJSON(root *cobra.Command, args []string) bool {
	command := root
	skip := false
	requested := false
	for _, arg := range args {
		if skip {
			skip = false
			continue
		}
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, value, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
			if name == "json" {
				requested = true
				if hasValue {
					requested, _ = strconv.ParseBool(value)
				}
				continue
			}
			flag := command.Flags().Lookup(name)
			if flag == nil {
				flag = root.PersistentFlags().Lookup(name)
			}
			if flag != nil && !hasValue && flag.NoOptDefVal == "" {
				skip = true
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		for _, child := range command.Commands() {
			if child.Name() == arg || child.HasAlias(arg) {
				command = child
				break
			}
		}
	}
	return requested
}

func renderError(out io.Writer, err error) error {
	if encodeErr := json.NewEncoder(out).Encode(protocol.ErrorResponse{Error: err.Error()}); encodeErr != nil {
		return fmt.Errorf("%w (write JSON error: %w)", err, encodeErr)
	}
	return renderedError{err}
}

func displayError(err error) bool {
	var rendered renderedError
	return !errors.As(err, &rendered)
}
