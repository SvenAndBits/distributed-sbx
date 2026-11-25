//go:build !linux

package vm

import (
	"context"
	"errors"
	"io"
)

const RelayProxyStateDir = "/run/distributed"

func RunRelayProxy(context.Context, string, string, string, int, io.Writer) error {
	return errors.New("relay proxy runs inside a Linux guest")
}
