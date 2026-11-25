package pty

import "strings"

// UTF8Locale returns the locale assignments for a UTF-8 terminal process.
// goos is the process's platform, not necessarily the node's: a macOS node's
// sandbox runs Linux. getenv reads the composed child environment, never the
// daemon's global environment.
//
// launchd commonly supplies no locale. macOS pbcopy then interprets UTF-8 as
// MacRoman, corrupting text independently of a harness's correct OSC 52 copy.
// Only character handling is changed; existing formatting locales survive.
func UTF8Locale(goos string, getenv func(string) string) map[string]string {
	fallback := "C.UTF-8"
	if goos == "darwin" {
		// Darwin does not supply Linux's C.UTF-8 locale.
		fallback = "en_US.UTF-8"
	}
	lang, ctype, all := getenv("LANG"), getenv("LC_CTYPE"), getenv("LC_ALL")
	if lang == "" {
		// Service managers may supply no language, unlike an interactive terminal.
		lang = fallback
	}
	if ctype == "" {
		ctype = lang
	}
	if all != "" {
		ctype = all
	}
	// Explicit assignments also override an image's inherited LC_ALL/LC_CTYPE
	// when the runtime merges a guest exec environment into its login environment.
	env := map[string]string{"LANG": lang, "LC_CTYPE": ctype, "LC_ALL": all}
	if utf8Locale(goos, ctype) {
		return env
	}
	if all != "" {
		// A caller's non-UTF-8 LC_ALL masks LC_CTYPE. Keep its effective settings
		// for every other category before releasing that blanket override.
		categories := []string{"LC_COLLATE", "LC_MESSAGES", "LC_MONETARY", "LC_NUMERIC", "LC_TIME"}
		if goos == "linux" {
			categories = append(categories, "LC_ADDRESS", "LC_IDENTIFICATION", "LC_MEASUREMENT", "LC_NAME", "LC_PAPER", "LC_TELEPHONE")
		}
		for _, category := range categories {
			env[category] = all
		}
		env["LC_ALL"] = ""
	}
	if utf8Locale(goos, lang) {
		fallback = lang
	}
	env["LC_CTYPE"] = fallback
	return env
}

func utf8Locale(goos, locale string) bool {
	// Darwin supplies a standalone UTF-8 character locale too.
	if goos == "darwin" && locale == "UTF-8" {
		return true
	}
	name, _, _ := strings.Cut(locale, "@")
	_, encoding, _ := strings.Cut(name, ".")
	return strings.EqualFold(encoding, "UTF-8") || strings.EqualFold(encoding, "UTF8")
}
