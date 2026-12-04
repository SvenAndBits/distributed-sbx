package pty_test

import (
	"maps"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
)

func TestUTF8Locale(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, goos string
		env, want  map[string]string
	}{
		{"mac-service", "darwin", nil, map[string]string{"LANG": "en_US.UTF-8", "LC_CTYPE": "en_US.UTF-8", "LC_ALL": ""}},
		{"linux-service", "linux", nil, map[string]string{"LANG": "C.UTF-8", "LC_CTYPE": "C.UTF-8", "LC_ALL": ""}},
		{"utf8-language", "darwin", map[string]string{"LANG": "de_DE.UTF-8"}, map[string]string{"LANG": "de_DE.UTF-8", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": ""}},
		{"ctype-precedence", "darwin", map[string]string{"LANG": "C", "LC_CTYPE": "de_DE.UTF-8"}, map[string]string{"LANG": "C", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": ""}},
		{"darwin-standalone-ctype", "darwin", map[string]string{"LC_CTYPE": "UTF-8"}, map[string]string{"LANG": "en_US.UTF-8", "LC_CTYPE": "UTF-8", "LC_ALL": ""}},
		{"linux-has-no-standalone-ctype", "linux", map[string]string{"LC_CTYPE": "UTF-8"}, map[string]string{"LANG": "C.UTF-8", "LC_CTYPE": "C.UTF-8", "LC_ALL": ""}},
		{"all-precedence", "darwin", map[string]string{"LANG": "C", "LC_CTYPE": "C", "LC_ALL": "de_DE.UTF-8"}, map[string]string{"LANG": "C", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": "de_DE.UTF-8"}},
		{"repair-ctype", "darwin", map[string]string{"LANG": "de_DE.UTF-8", "LC_CTYPE": "C"}, map[string]string{"LANG": "de_DE.UTF-8", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": ""}},
		{"preserve-formatting", "darwin", map[string]string{"LANG": "de_DE.ISO8859-1", "LC_TIME": "C"}, map[string]string{"LANG": "de_DE.ISO8859-1", "LC_CTYPE": "en_US.UTF-8", "LC_ALL": "", "LC_TIME": "C"}},
		{"encoding-alias", "linux", map[string]string{"LANG": "de_DE.utf8@euro"}, map[string]string{"LANG": "de_DE.utf8@euro", "LC_CTYPE": "de_DE.utf8@euro", "LC_ALL": ""}},
		{"not-an-encoding", "linux", map[string]string{"LANG": "notUTF-8"}, map[string]string{"LANG": "notUTF-8", "LC_CTYPE": "C.UTF-8", "LC_ALL": ""}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := make(map[string]string)
			maps.Copy(got, test.env)
			maps.Copy(got, pty.UTF8Locale(test.goos, func(key string) string { return test.env[key] }))
			if !maps.Equal(got, test.want) {
				t.Fatalf("locale = %v, want %v", got, test.want)
			}
			maps.Copy(got, pty.UTF8Locale(test.goos, func(key string) string { return got[key] }))
			if !maps.Equal(got, test.want) {
				t.Fatalf("normalizing twice changed locale to %v", got)
			}
		})
	}
}

func TestUTF8LocalePreservesNonCharacterCategoriesUnderLCAll(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			env := map[string]string{"LANG": "de_DE.UTF-8", "LC_CTYPE": "en_US.UTF-8", "LC_ALL": "C", "LC_TIME": "de_DE.UTF-8"}
			maps.Copy(env, pty.UTF8Locale(goos, func(key string) string { return env[key] }))
			if env["LC_ALL"] != "" || env["LC_CTYPE"] != "de_DE.UTF-8" || env["LANG"] != "de_DE.UTF-8" {
				t.Fatalf("LC_ALL still masks UTF-8 or replaced the language: %v", env)
			}
			for _, category := range []string{"LC_COLLATE", "LC_MESSAGES", "LC_MONETARY", "LC_NUMERIC", "LC_TIME"} {
				if env[category] != "C" {
					t.Errorf("%s = %q, want the previously effective C locale", category, env[category])
				}
			}
			for _, category := range []string{"LC_ADDRESS", "LC_IDENTIFICATION", "LC_MEASUREMENT", "LC_NAME", "LC_PAPER", "LC_TELEPHONE"} {
				value, present := env[category]
				if goos == "linux" && value != "C" {
					t.Errorf("%s = %q, want C", category, value)
				}
				if goos == "darwin" && present {
					t.Errorf("Darwin gained Linux category %s", category)
				}
			}
		})
	}
}
