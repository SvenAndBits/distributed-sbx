package vm

import (
	"maps"
	"testing"
)

func TestGuestTerminalLocale(t *testing.T) {
	// Even a macOS host's locale is not a source for Linux guest launches.
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("LC_ALL", "en_US.UTF-8")
	for _, test := range []struct {
		name, config string
		launch, want map[string]string
	}{
		{
			name: "no-image-locale", config: `{ "env": [{"key":"PATH","value":"/image/bin"}] }`,
			want: map[string]string{"LANG": "C.UTF-8", "LC_CTYPE": "C.UTF-8", "LC_ALL": ""},
		},
		{
			name: "image-utf8-language", config: `{ "env": [{"key":"LANG","value":"de_DE.UTF-8"}] }`,
			want: map[string]string{"LANG": "de_DE.UTF-8", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": ""},
		},
		{
			name: "image-utf8-all", config: `{ "env": [{"key":"LANG","value":"C"},{"key":"LC_ALL","value":"de_DE.UTF-8"}] }`,
			want: map[string]string{"LANG": "C", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": "de_DE.UTF-8"},
		},
		{
			name: "image-non-utf8-all", config: `{ "env": [{"key":"LANG","value":"de_DE.UTF-8"},{"key":"LC_ALL","value":"C"},{"key":"LC_TIME","value":"de_DE.UTF-8"}] }`,
			launch: map[string]string{"LC_NUMERIC": "de_DE.UTF-8"},
			want: map[string]string{
				"LANG": "de_DE.UTF-8", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": "",
				"LC_COLLATE": "C", "LC_MESSAGES": "C", "LC_MONETARY": "C", "LC_NUMERIC": "C", "LC_TIME": "C",
				"LC_ADDRESS": "C", "LC_IDENTIFICATION": "C", "LC_MEASUREMENT": "C", "LC_NAME": "C", "LC_PAPER": "C", "LC_TELEPHONE": "C",
			},
		},
		{
			name: "launch-clears-image-all", config: `{ "env": [{"key":"LANG","value":"de_DE.UTF-8"},{"key":"LC_ALL","value":"C"}] }`,
			launch: map[string]string{"LC_ALL": ""},
			want:   map[string]string{"LANG": "de_DE.UTF-8", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": ""},
		},
		{
			name: "launch-ctype-over-image-lang", config: `{ "env": [{"key":"LANG","value":"C"}] }`,
			launch: map[string]string{"LC_CTYPE": "de_DE.UTF-8"},
			want:   map[string]string{"LANG": "C", "LC_CTYPE": "de_DE.UTF-8", "LC_ALL": ""},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := maps.Clone(test.launch)
			env, err := guestTerminalLocale(test.config, test.launch)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(env, test.want) {
				t.Fatalf("launch environment = %v, want %v", env, test.want)
			}
			if !maps.Equal(test.launch, before) {
				t.Fatalf("launch mutated the topic's environment: %v", test.launch)
			}
		})
	}
}

func TestGuestTerminalLocaleRejectsMalformedConfiguration(t *testing.T) {
	t.Parallel()
	for _, config := range []string{"", "{", `{"env":42}`, `{"env":[{"key":"LANG","value":42}]}`} {
		if env, err := guestTerminalLocale(config, nil); err == nil || env != nil {
			t.Fatalf("config %q returned env %v, err %v", config, env, err)
		}
	}
}
