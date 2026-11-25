package projectimage

import (
	"slices"
	"testing"
)

func TestBaseHostsReadsEveryFromLine(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		dockerfile string
		args       map[string]string
		want       []string
	}{
		{name: "a bare Hub image", dockerfile: "FROM debian:bookworm\n", want: []string{"docker.io"}},
		{name: "a Hub image under a namespace", dockerfile: "FROM acme/sandbox-base:latest\n", want: []string{"docker.io"}},
		{name: "a registry with a dot", dockerfile: "FROM dhi.io/sbx-templates:claude-code\n", want: []string{"dhi.io"}},
		{name: "a registry with a port", dockerfile: "FROM localhost:5000/base\n", want: []string{"localhost:5000"}},
		{name: "localhost without a port", dockerfile: "FROM localhost/base\n", want: []string{"localhost"}},
		{name: "scratch pulls nothing", dockerfile: "FROM scratch\nCOPY a /a\n"},
		{name: "a platform flag is skipped", dockerfile: "FROM --platform=linux/amd64 ghcr.io/org/base\n", want: []string{"ghcr.io"}},
		{
			name:       "a stage alias is not a host",
			dockerfile: "FROM ghcr.io/org/build AS build\nRUN make\nFROM build\n",
			want:       []string{"ghcr.io"},
		},
		{
			name:       "a stage alias is matched case-insensitively",
			dockerfile: "FROM ghcr.io/org/build as Build\nFROM BUILD\n",
			want:       []string{"ghcr.io"},
		},
		{
			name:       "hosts are listed once each, in order",
			dockerfile: "FROM dhi.io/a\nFROM docker.io/b\nFROM dhi.io/c\nFROM alpine\n",
			want:       []string{"dhi.io", "docker.io"},
		},
		{name: "an ARG-shaped base cannot be predicted", dockerfile: "ARG BASE\nFROM ${BASE}\nFROM $BASE:tag\n"},
		{name: "lowercase from is still from", dockerfile: "from dhi.io/x\n", want: []string{"dhi.io"}},
		{name: "indented and blank lines", dockerfile: "\n   FROM   dhi.io/x   \n\n", want: []string{"dhi.io"}},
		{name: "no FROM at all", dockerfile: "RUN echo hi\n"},
		{
			name:       "forward copy stage is not an image",
			dockerfile: "FROM scratch AS result\nCOPY --from=assets /data /data\nFROM assets.example/data AS assets\n",
			want:       []string{"assets.example"},
		},
		{
			name:       "global defaults and external stages",
			dockerfile: "ARG BASE=private.example/base\nFROM ${BASE} AS base\nCOPY --from=tools.example/tool /tool /tool\nRUN --mount=type=bind,from=mount.example/data,target=/data true\nCOPY --from=0 /a /b\n",
			want:       []string{"private.example", "tools.example", "mount.example"},
		},
		{
			name:       "explicit build argument wins over default",
			dockerfile: "ARG BASE=old.example/base\nFROM $BASE\n",
			args:       map[string]string{"BASE": "new.example/base"},
			want:       []string{"new.example"},
		},
		{
			name:       "frontend and continued external copy",
			dockerfile: "# syntax=frontend.example/dockerfile:1\nFROM scratch\nCOPY \\\n --from=tools.example/tool /bin /bin\n",
			want:       []string{"frontend.example", "tools.example"},
		},
		{
			name:       "a build arg resolves the base, both spellings",
			dockerfile: "ARG BASE\nFROM ${BASE}\nFROM $BASE\n",
			args:       map[string]string{"BASE": "registry.example/devbox:cfg-abc"},
			want:       []string{"registry.example"},
		},
		{
			name:       "the longest arg name wins the substitution",
			dockerfile: "ARG BASE_IMAGE\nFROM $BASE_IMAGE\n",
			args:       map[string]string{"BASE": "wrong.example/x", "BASE_IMAGE": "right.example/y"},
			want:       []string{"right.example"},
		},
		{
			name:       "an arg the build does not set stays unpredictable",
			dockerfile: "FROM ${OTHER}\n",
			args:       map[string]string{"BASE": "registry.example/x"},
		},
		{
			name:       "an unset longer name is not half-eaten by a shorter arg",
			dockerfile: "FROM $BASEIMAGE\n",
			args:       map[string]string{"BASE": "registry.example/x"},
		},
		{
			name:       "a substituted value is not re-scanned for references",
			dockerfile: "ARG A\nFROM $A\n",
			args:       map[string]string{"A": "prefix.example/$B", "B": "resolved.example/y"},
		},
		{
			name:       "a default-value form stays unpredictable",
			dockerfile: "FROM ${BASE:-docker.io/fallback}\n",
			args:       map[string]string{"BASE": "registry.example/x"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := BaseHosts([]byte(tc.dockerfile), tc.args)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("BaseHosts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSyntaxRegistryUsesBuildKitDirectiveRules(t *testing.T) {
	for _, directive := range []string{
		"#syntax=frontend.example/Dockerfile:1",
		"# syntax=frontend.example/Dockerfile:1",
		"# syntax = frontend.example/Dockerfile:1",
		"# SyNtAx\t=\tfrontend.example/Dockerfile:1  \r",
		"# escape=`\n# syntax=frontend.example/Dockerfile:1",
		"#check=skip=JSONArgsRecommended\n#syntax=frontend.example/Dockerfile:1",
		"\ufeff#!/usr/bin/env docker\n#syntax=frontend.example/Dockerfile:1",
	} {
		t.Run(directive, func(t *testing.T) {
			if ref := dockerSyntax([]byte(directive + "\nFROM scratch\n")); ref != "frontend.example/Dockerfile:1" {
				t.Fatalf("syntax reference = %q", ref)
			}
			if hosts := BaseHosts([]byte(directive+"\nFROM scratch\n"), nil); !slices.Equal(hosts, []string{"frontend.example"}) {
				t.Fatalf("syntax hosts = %v", hosts)
			}
		})
	}
	for _, prefix := range []string{"\n", "# ordinary comment\n", "#unknown=value\n", "FROM scratch\n", "#escape=`\n#escape=`\n", " "} {
		if ref := dockerSyntax([]byte(prefix + "#syntax=ignored.example/frontend\nFROM scratch\n")); ref != "" {
			t.Fatalf("directive after %q was accepted: %q", prefix, ref)
		}
	}
}

// Every name of Docker Hub is the one authority a mapping is written under, on
// an explicit pull and on a FROM line alike.
func TestDockerHubNamesResolveToOneAuthority(t *testing.T) {
	for _, ref := range []string{
		"alpine:3",
		"library/alpine:3",
		"docker.io/library/alpine:3",
		"index.docker.io/library/alpine:3",
		"registry-1.docker.io/library/alpine:3",
		"registry.hub.docker.com/library/alpine:3",
		"INDEX.DOCKER.IO/library/alpine:3",
	} {
		if got := RegistryHost(ref); got != "docker.io" {
			t.Errorf("RegistryHost(%q) = %q, want docker.io", ref, got)
		}
	}
	if got := RegistryHost("europe-docker.pkg.dev/p/base:1"); got != "europe-docker.pkg.dev" {
		t.Errorf("RegistryHost(other) = %q", got)
	}
	got := BaseHosts([]byte("FROM index.docker.io/library/alpine:3\nFROM registry.hub.docker.com/busybox\n"), nil)
	if len(got) != 1 || got[0] != "docker.io" {
		t.Errorf("BaseHosts = %v, want one docker.io", got)
	}
}
