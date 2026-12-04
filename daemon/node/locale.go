package node

import (
	goruntime "runtime"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
)

// terminalLocale runs after project overrides, on the environment owned by this
// launch. Internal commands retain their own deliberately chosen locales.
func terminalLocale(env []string) []string {
	for key, value := range pty.UTF8Locale(goruntime.GOOS, func(key string) string {
		return environValue(env, key)
	}) {
		env = setEnviron(env, key, value)
	}
	return env
}
