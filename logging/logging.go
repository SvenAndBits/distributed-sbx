// Package logging sets the process-wide log level for both daemons.
//
// Neither daemon had one, which made every slog.Debug call in the tree
// unreachable: the default handler stops at Info. The level arrives as a flag
// or an environment variable, so a packaged daemon can be turned up from its
// env file without touching its unit.
package logging

import (
	"fmt"
	"log/slog"
	"strings"
)

// levels is the whole contract: exactly these four, so the flag help, the env
// file comment and the error below all describe what is actually accepted.
// slog's own UnmarshalText would also take offset forms like "warn+2".
var levels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// Setup sets the default logger's level to the named one — "debug", "info",
// "warn" or "error", case-insensitive.
//
// The level, not the logger: the handler stays the log-package one both
// daemons have always written through, so nothing about the journal changes
// but how much reaches it. That also keeps this safe to hit from the tests
// that run `serve` — installing the default level installs what was already
// there.
func Setup(level string) error {
	parsed, ok := levels[strings.ToLower(level)]
	if !ok {
		return fmt.Errorf("log level %q is not one of debug, info, warn, error", level)
	}

	slog.SetLogLoggerLevel(parsed)

	return nil
}
