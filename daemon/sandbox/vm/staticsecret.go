package vm

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

// StaticSecret is one of the project's own values — a name in `secrets.allow`,
// the value an operator put in a `secrets.sources` file — shaped for the same
// wire substitution the clone and the repo-service grant ride. Create registers
// the real value with the runtime host-side; the guest is handed a placeholder
// under the declared name, and the runtime swaps the two only on traffic
// leaving the VM toward the destinations the project declared for that name.
//
// The fields are unexported for the reason CloneSecret's are: once constructed,
// the value is readable by nothing outside this package. The placeholder is the
// one part a caller takes further, because the guest has to be given it.
type StaticSecret struct {
	// envVar is the declared name — the variable the guest holds the
	// placeholder in, and the name the project's own code reads.
	envVar string
	// value is the operator-provisioned secret. Only createOptions reads it, to
	// hand it to the runtime host-side.
	value string
	// allow are the declared destinations in the runtime's host form,
	// lowercased and without ports: an exact hostname as itself, a leading-dot
	// suffix as the runtime's wildcard — `.example.com` becomes
	// `*.example.com`, which the runtime matches against the domain and its
	// subdomains, the config file's own reading of the leading dot.
	allow []string
	// egress is the declared destinations exactly as the project wrote them,
	// ports and leading dots intact — the entries the network policy opens, so
	// declaring where a value may travel is what grants the route there.
	egress []string
	// placeholder is what the guest holds instead of the value.
	placeholder string
}

// StaticPlaceholder is the string a topic's guest holds in place of one
// declared secret.
//
// Derived from the topic and the name rather than randomly minted, which is
// where it differs from the clone's: the clone secret is constructed once per
// preparation and travels to the boot in the same call, but a static secret's
// placeholder has to be handed to every terminal the topic ever
// starts — including the ones started after the node restarts and reattaches to
// a VM whose secrets were registered by a process that is gone. A derived
// placeholder is recomputable from what the node always has, so nothing has to
// be persisted, and it keeps the property the random one was for: unique per
// topic and per name, so a placeholder lifted out of one VM is not another's.
//
// Predictability costs nothing here. A placeholder is not a credential: the
// guest already holds its own, and knowing another topic's buys nothing because
// substitution happens against that topic's own sandbox registration.
func StaticPlaceholder(topic, name string) string {
	sum := sha256.Sum256([]byte(topic + "\x00" + name))
	return "distributed-secret-" + hex.EncodeToString(sum[:8])
}

// StaticPlaceholders is the guest environment half of the same thing: the
// declared names mapped to the placeholders the guest holds them in, computed
// without any value being read. It is what a terminal spawn needs —
// no secret is loaded to start a process, only the sentinels that stand for
// them inside the VM.
func StaticPlaceholders(topic string, allow map[string][]string) map[string]string {
	if len(allow) == 0 {
		return nil
	}
	env := make(map[string]string, len(allow))
	for name := range allow {
		env[name] = StaticPlaceholder(topic, name)
	}
	return env
}

// GuestInterceptionCA is where the guest's own init writes the certificate
// authority the runtime signs an intercepted destination's certificate with.
// The path is the runtime's, not ours — its init copies the CA into each
// distribution's anchor directory at boot — and it is named here because
// CAGuestEnvVar hands it to the guest, and because a Compose build mounting it
// as a secret is the documented way past a terminated destination
// (`docs/sandbox-builds.md`).
const GuestInterceptionCA = "/usr/local/share/ca-certificates/microsandbox-ca.crt"

// CAGuestEnvVar is the variable holding GuestInterceptionCA in the guest. A
// project reads it where a path is wanted and nothing more is: a `docker build`
// step's container carries its base image's roots, never the guest's, so the
// project's own Compose file mounts this file into the steps that fetch.
// Unset — on a developer's machine, off any sandbox — the same file falls back
// to an empty mount and the build is unchanged, which is the whole reason it is
// a variable rather than a path written into the project.
const CAGuestEnvVar = "DISTRIBUTED_CA"

// TopicGuestEnv is the environment every preparation and terminal in
// a topic receives: the project's plaintext declarations with the node's own
// facts and its static-secret placeholders applied last. Keeping this
// composition here makes the guest use the same topic-scoped placeholder the
// runtime registered at boot.
//
// The interception CA is a fact about the running guest, not this declaration.
// guestExecEnv supplies its path only when the runtime's anchor actually exists.
func TopicGuestEnv(topic string, cfg *sandbox.Config, checkout string) (map[string]string, error) {
	env := map[string]string{}
	// Ad-hoc sandboxes have no checkout; only inline environment values apply.
	if checkout == "" {
		for name, value := range cfg.Env.Vars {
			env[name] = value
		}
	} else {
		var err error
		env, err = cfg.LoadEnv(checkout)
		if err != nil {
			return nil, fmt.Errorf("load topic environment: %w", err)
		}
	}
	delete(env, CAGuestEnvVar)
	for name, placeholder := range StaticPlaceholders(topic, cfg.Secrets.Allow) {
		env[name] = placeholder
	}
	// Credential authority: only the selected GitLab deployment receives glab
	// placeholders. Their presence does not register any API substitution grant.
	if cfg.Project.Provider == projectidentity.GitLab {
		u, err := url.Parse(cfg.Project.Instance)
		if err != nil || cfg.Project.Validate() != nil {
			return nil, errors.New("GitLab guest environment requires a valid selected project instance")
		}
		env["GITLAB_TOKEN"] = GuestGitLabTokenPlaceholder
		env["GITLAB_HOST"] = u.Host
		env["GLAB_GIT_PROTOCOL"] = "https"
		env["GLAB_SEND_TELEMETRY"] = "false"
		delete(env, "GITLAB_SUBFOLDER")
		if u.Path != "" {
			env["GITLAB_SUBFOLDER"] = strings.Trim(u.Path, "/")
		}
	}
	return env, nil
}

// NewStaticSecrets pairs the topic's declared destinations with the values
// loaded from the project's sources, in declared-name order so a boot's options
// are the same list every time. values is what Config.LoadSecrets returned, so
// every declared name has one — a name without a value never reaches here,
// having failed preparation where the operator can be told which file to write.
//
// Two names that minted the same placeholder would be one secret substituted
// for the other's traffic, so it refuses rather than booting: the derivation is
// a truncated hash, and however unlikely a collision inside one topic is, "very
// unlikely" is not a thing to leave a credential resting on.
func NewStaticSecrets(topic string, allow map[string][]string, values map[string]string) ([]*StaticSecret, error) {
	names := make([]string, 0, len(allow))
	for name := range allow {
		names = append(names, name)
	}
	slices.Sort(names)

	minted := make(map[string]string, len(names))
	secrets := make([]*StaticSecret, 0, len(names))
	for _, name := range names {
		placeholder := StaticPlaceholder(topic, name)
		if other, taken := minted[placeholder]; taken {
			return nil, fmt.Errorf("secrets.allow: %s and %s mint the same guest placeholder; rename one", other, name)
		}
		minted[placeholder] = name
		secret := &StaticSecret{
			envVar:      name,
			value:       values[name],
			egress:      slices.Clone(allow[name]),
			placeholder: placeholder,
		}
		for _, entry := range allow[name] {
			host, _ := sandbox.SplitHost(strings.ToLower(entry))
			if suffix, ok := strings.CutPrefix(host, "."); ok {
				host = "*." + suffix
			}
			secret.allow = append(secret.allow, host)
		}
		secrets = append(secrets, secret)
	}
	return secrets, nil
}

// Placeholder is what the guest holds under this secret's name.
func (s *StaticSecret) Placeholder() string { return s.placeholder }

// String keeps the value out of anything that formats the secret, exactly as
// CloneSecret.String does and for the same reason. Value receiver, so the
// redaction holds for a dereferenced secret too.
func (s StaticSecret) String() string {
	return fmt.Sprintf("StaticSecret{env: %s, allow: %s, value: REDACTED}",
		s.envVar, strings.Join(s.allow, " "))
}

// GoString covers %#v with the same redaction as String.
func (s StaticSecret) GoString() string { return s.String() }
