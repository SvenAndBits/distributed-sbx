package vm

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
)

// guestTerminalLocale uses the same base-plus-exec environment as the runtime.
// The stored sandbox config already includes the image's defaults. ConfigJSON
// retains its env array; the pinned Go SDK's Config() decoder drops that field.
// Only launch assignments are returned: the runtime supplies the base itself.
func guestTerminalLocale(configJSON string, launch map[string]string) (map[string]string, error) {
	var config struct {
		Env []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"env"`
	}
	if err := json.Unmarshal([]byte(configJSON), &config); err != nil {
		return nil, fmt.Errorf("decode sandbox environment for terminal locale: %w", err)
	}
	base := make(map[string]string, len(config.Env))
	for _, entry := range config.Env {
		base[entry.Key] = entry.Value
	}
	env := make(map[string]string, len(launch)+3)
	maps.Copy(env, launch)
	maps.Copy(env, pty.UTF8Locale("linux", func(key string) string {
		// The caller can explicitly clear an image's LC_ALL with an empty value.
		if value, supplied := launch[key]; supplied {
			return value
		}
		return base[key]
	}))
	return env, nil
}
