package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The declared environment and the static secret values, read from the host
// checkout. Config only ever said what a project asks for; this is where the
// asking is answered.
//
// Two readers, one file format, and deliberately different rules on top of it:
//
//   - LoadEnv reads `env.files` and `env.vars` — plaintext, non-secret by
//     contract, and delivered to the guest as real values.
//   - LoadSecrets reads `secrets.sources` — operator-provisioned, gitignored,
//     and never delivered to the guest at all. Only the names `secrets.allow`
//     declares are taken, each one becomes a wire-substituted placeholder, and
//     a value the sources hold that nobody declared is left behind.
//
// Every path here is checkout-relative, which Config.Validate already enforced:
// absolute paths, `~` and anything escaping the checkout are refused at parse
// time, so these functions join and read rather than re-deciding what a legal
// path is.

// EnvFileFormat is what both readers accept, stated once because operators
// write both kinds of file by hand:
//
//	# a comment line
//	NAME=value
//	export NAME=value        # the `export` prefix is tolerated
//	NAME="value with spaces" # matching surrounding quotes are stripped
//
// Blank lines and comments are skipped. There is no interpolation, no
// continuation and no multi-line value: a value is the rest of the line, and
// what it says is what the guest gets. A line without `=`, or with a name that
// is not an environment variable name, is an error naming the file and the
// line number and nothing else — a typo in a secret source is not something to
// read past, and the line it is on holds the secret.
const EnvFileFormat = "NAME=value, one per line, # comments, optional surrounding quotes"

// ParseEnvFile reads the format above. name is only used in errors.
//
// A malformed line is reported by file and line number, never by its content.
// These files are `secrets.sources` as often as they are plaintext env, and a
// parse error travels: composeStaticSecrets hands it to failPrep, which writes
// it to the operation's diagnostics file, sends it to the hub and logs it. A
// line with a fumbled `=` is a secret with a space in it, and quoting it would
// put that secret in all three.
func ParseEnvFile(name string, data []byte) (map[string]string, error) {
	vars := map[string]string{}
	for i, line := range strings.Split(string(data), "\n") {
		text := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		text = strings.TrimPrefix(text, "export ")
		key, value, ok := strings.Cut(text, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: not NAME=value", name, i+1)
		}
		key = strings.TrimSpace(key)
		if !envName.MatchString(key) {
			return nil, fmt.Errorf("%s:%d: the name before = is not a valid environment variable name", name, i+1)
		}
		vars[key] = unquote(strings.TrimSpace(value))
	}
	return vars, nil
}

// unquote strips one pair of matching surrounding quotes. Anything else — a
// lone quote, an inner quote, a value that is not quoted at all — is the
// value, verbatim.
func unquote(value string) string {
	if len(value) < 2 {
		return value
	}
	quote := value[0]
	if (quote == '"' || quote == '\'') && value[len(value)-1] == quote {
		return value[1 : len(value)-1]
	}
	return value
}

// LoadEnv reads the project's declared plaintext environment out of the host
// checkout: `env.files` in the order they are declared, each one merged over
// the last, then `env.vars` over all of them — inline wins, which is what the
// contract promises and the only precedence a reader of the file could guess.
//
// A required file that is not there fails, naming it: the project said the
// harness needs that environment, and a terminal opened without it is a
// terminal that behaves differently for a reason nobody can see. `optional:
// true` is the project saying otherwise, and an absent one is skipped in
// silence.
func (c *Config) LoadEnv(checkout string) (map[string]string, error) {
	vars := map[string]string{}
	for _, f := range c.Env.Files {
		file := filepath.Join(checkout, filepath.FromSlash(f.Path))
		data, err := os.ReadFile(file)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && f.Optional {
				continue
			}
			return nil, fmt.Errorf("env.files: %s: %w", f.Path, err)
		}
		read, err := ParseEnvFile(f.Path, data)
		if err != nil {
			return nil, fmt.Errorf("env.files: %w", err)
		}
		for k, v := range read {
			vars[k] = v
		}
	}
	for k, v := range c.Env.Vars {
		vars[k] = v
	}
	return vars, nil
}

// LoadSecrets reads `secrets.sources` and answers with a value for every name
// `secrets.allow` declares — the project's own names, and the ones a selected
// static catalog service contributed when the config was parsed.
//
// The two halves of the contract that are easy to get backwards:
//
//   - A name `integrations.secrets` declares is minted by the hub against an
//     approved identity and is never read from a source: it is absent from the
//     answer, and its absence is not a failure. The node fills it in before the
//     boot. A source that holds a value for such a name is the failure.
//   - A declared name with no value in any source fails, naming the names. The
//     VM would otherwise boot with a placeholder standing for nothing, and the
//     first request that used it would fail somewhere far away from the cause.
//   - A value a source holds that nobody declared is not injected and is not an
//     error. Its name is returned as undeclared, for the caller to warn about.
//     An operator's source file is theirs; carrying every value in it into a VM
//     because it happened to be in the file is exactly the accident `allow`
//     exists to prevent.
//
// A source file that is not there fails, naming it. Sources are gitignored, so
// an absent one is the normal shape of "this checkout was never provisioned" —
// and the honest answer to that is to say which file the operator has to write,
// not to fail later with a missing value whose file nobody named.
//
// The returned values are real secrets: they go to the runtime host-side and
// nowhere else. Nothing here puts one in an error, and callers must not either.
func (c *Config) LoadSecrets(checkout string) (values map[string]string, undeclared []string, err error) {
	available := map[string]string{}
	for _, source := range c.Secrets.Sources {
		file := filepath.Join(checkout, filepath.FromSlash(source))
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			return nil, nil, fmt.Errorf("secrets.sources: %s: %w", source, readErr)
		}
		read, parseErr := ParseEnvFile(source, data)
		if parseErr != nil {
			return nil, nil, fmt.Errorf("secrets.sources: %w", parseErr)
		}
		for k, v := range read {
			available[k] = v
		}
	}

	minted := c.MintedSecrets()

	values = make(map[string]string, len(c.Secrets.Allow))
	var missing []string
	for name := range c.Secrets.Allow {
		value, ok := available[name]
		if slices.Contains(minted, name) {
			// The hub mints this one against an approved identity, so the
			// checkout holds no value for it and its absence is not missing.
			// A source that does hold one is two credentials under one name,
			// and nothing downstream could say which the guest is using.
			if ok && value != "" {
				return nil, nil, fmt.Errorf(
					"secrets.allow: %s is minted by integrations.secrets and also has a value in %s; one name, one source",
					name, strings.Join(c.Secrets.Sources, ", "),
				)
			}
			continue
		}
		if !ok || value == "" {
			missing = append(missing, name)
			continue
		}
		values[name] = value
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		where := "no secrets.sources are declared"
		if len(c.Secrets.Sources) > 0 {
			where = strings.Join(c.Secrets.Sources, ", ")
		}
		// A name the project did not write is named together with the service
		// that asked for it: selecting the service is the only trace of that
		// name in the operator's own file, so without it the failure points at
		// a variable that appears nowhere they can look.
		named := make([]string, 0, len(missing))
		for _, name := range missing {
			if service, ok := c.ServiceSecrets[name]; ok {
				named = append(named, fmt.Sprintf("%s (the %s service)", name, service))
				continue
			}
			named = append(named, name)
		}
		return nil, nil, fmt.Errorf("secrets.allow: no value for %s in %s",
			strings.Join(named, ", "), where)
	}

	for name := range available {
		if _, declared := c.Secrets.Allow[name]; !declared {
			undeclared = append(undeclared, name)
		}
	}
	slices.Sort(undeclared)
	return values, undeclared, nil
}
