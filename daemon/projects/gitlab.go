package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// GitLabPossible is deliberately only an executable-presence check. Credentials
// and deployment configuration are checked by preparation, never inventory polls.
func (c *Checkout) GitLabPossible() bool {
	_, err := exec.LookPath("glab")
	return c.Dir != "" && err == nil
}

func gitLabHostEnv(project projectidentity.Descriptor) []string {
	u, _ := url.Parse(project.Instance)
	env := make([]string, 0, len(os.Environ())+4)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		// Credential boundary: managed clone diagnostics reach hub logs, so CLI
		// debug output and Git credential/HTTP tracing must not be inherited.
		if strings.HasPrefix(key, "GIT_TRACE") || key == "GIT_CURL_VERBOSE" || key == "GLAB_DEBUG" {
			continue
		}
		// Caller validation: the selected host and noninteractive operation must
		// not be replaced by daemon-user defaults. Protocol and auth stay local.
		if key != "GITLAB_HOST" && key != "GLAB_NO_PROMPT" && key != "GIT_TERMINAL_PROMPT" && key != "GLAB_CHECK_UPDATE" && key != "GLAB_SEND_TELEMETRY" {
			env = append(env, entry)
		}
	}
	// Automation needs repository reads, not glab usage-report writes.
	return append(env, "GITLAB_HOST="+u.Host, "GLAB_NO_PROMPT=1", "GIT_TERMINAL_PROMPT=0", "GLAB_CHECK_UPDATE=false", "GLAB_SEND_TELEMETRY=false", "GLAB_DEBUG=false")
}

func prepareGitLab(ctx context.Context, project projectidentity.Descriptor, dir string) error {
	if _, err := exec.LookPath("glab"); err != nil {
		return fmt.Errorf("%w: install glab 1.128.0 on the node and configure authentication for %s", ErrUnsupported, project.Instance)
	}
	u, _ := url.Parse(project.Instance)
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "glab", args...)
		cmd.Env, cmd.Dir = gitLabHostEnv(project), dir
		return cmd
	}
	get := func(key string) (string, error) {
		out, err := command("config", "get", key, "--host", u.Host).Output()
		if err != nil {
			return "", fmt.Errorf("read glab %s for %s: %w", key, u.Host, err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	apiHost, err := get("api_host")
	if err != nil {
		return err
	}
	apiProtocol, err := get("api_protocol")
	if err != nil {
		return err
	}
	subfolder, err := get("subfolder")
	if err != nil {
		return err
	}
	// Caller validation: one glab hostname configuration cannot safely select
	// credentials for two deployments with different roots or API endpoints.
	if (apiHost != "" && !strings.EqualFold(apiHost, u.Host)) || apiProtocol != "https" || strings.Trim(subfolder, "/") != strings.Trim(u.Path, "/") {
		return fmt.Errorf("glab configuration does not match %s: configure api_host=%s, api_protocol=https and subfolder=%q for host %s", project.Instance, u.Host, strings.Trim(u.Path, "/"), u.Host)
	}
	skipTLS, err := get("skip_tls_verify")
	if err != nil {
		return err
	}
	// Network trust: GitLab preparation must not disable certificate verification.
	if skipTLS != "" && skipTLS != "false" {
		return errors.New("glab skip_tls_verify must be false; configure the instance CA instead")
	}
	protocol, err := get("git_protocol")
	if err != nil {
		return err
	}
	if protocol != "ssh" && protocol != "https" {
		return errors.New("glab git_protocol must be ssh or https")
	}
	// Authentication output may include credential details. Return only the
	// operation and selected instance, never the CLI's status output.
	if err := command("auth", "status", "--hostname", u.Host).Run(); err != nil {
		return fmt.Errorf("glab authentication for %s failed: configure the node user's glab authentication: %w", project.Instance, err)
	}
	if protocol == "https" {
		probe := exec.CommandContext(ctx, "git", "credential", "fill")
		probe.Dir, probe.Env = dir, gitLabHostEnv(project)
		probe.Stdin = strings.NewReader("url=" + project.Instance + "/" + project.Namespace + ".git\n\n")
		out, err := probe.Output()
		values := make(map[string]string)
		for line := range strings.SplitSeq(string(out), "\n") {
			key, value, _ := strings.Cut(line, "=")
			values[key] = value
		}
		// Caller validation: HTTPS cloning needs a functioning Git credential
		// helper, not merely a token available to the glab metadata client.
		if err != nil || values["password"] == "" || values["username"] == "" {
			return fmt.Errorf("git HTTPS credential helper cannot authenticate %s; configure the node user's Git credential helper for glab", project.Instance)
		}
	}
	return nil
}

func containedPath(root, path string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve project directory: %w", err)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve checkout directory: %w", err)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: checkout must remain inside the project directory", ErrInvalid)
	}
	current := root
	for _, segment := range append([]string{""}, strings.Split(rel, string(filepath.Separator))...) {
		current = filepath.Join(current, segment)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect project directory: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%w: project path contains a symlink or non-directory at %s", ErrInvalid, current)
		}
	}
	return nil
}

func verifyGitLabCheckout(ctx context.Context, project projectidentity.Descriptor, source protocol.RepositorySource, dir string) error {
	if err := verifyGitLabCheckoutSource(ctx, project, source, dir); err != nil {
		return err
	}
	return ValidateGitLabBinding(ctx, dir, project)
}

// A freshly completed clone is checked before its immutable binding is written.
func verifyGitLabCheckoutSource(ctx context.Context, project projectidentity.Descriptor, source protocol.RepositorySource, dir string) error {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil || strings.TrimSpace(string(out)) != dir {
		return fmt.Errorf("%w: %s is not a GitLab checkout root", ErrInvalid, dir)
	}
	out, err = exec.CommandContext(ctx, "git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return fmt.Errorf("read GitLab checkout origin: %w", err)
	}
	remote := strings.TrimSpace(string(out))
	if source.MatchesProjectRemote(project, remote) {
		return nil
	}
	return fmt.Errorf("%w: %s does not belong to GitLab project %s", ErrInvalid, dir, project.Namespace)
}

const gitLabBindingKey = "distributed.projectIdentity"

type gitLabCheckoutBinding struct {
	Provider   projectidentity.Provider `json:"provider"`
	Instance   string                   `json:"instance"`
	UpstreamID int64                    `json:"upstreamId"`
}

func gitLabBinding(project projectidentity.Descriptor) (string, error) {
	// Caller validation: a namespace or current URL cannot establish which
	// upstream repository supplied a checkout's files and configuration.
	if project.Provider != projectidentity.GitLab || project.UpstreamID == nil || *project.UpstreamID <= 0 {
		return "", fmt.Errorf("%w: GitLab checkout requires a known upstream project ID", ErrInvalid)
	}
	encoded, err := json.Marshal(gitLabCheckoutBinding{Provider: project.Provider, Instance: project.Instance, UpstreamID: *project.UpstreamID})
	if err != nil {
		return "", fmt.Errorf("encode GitLab checkout identity: %w", err)
	}
	return string(encoded), nil
}

// ValidateGitLabBinding checks the immutable identity in repository-local Git
// configuration without changing it. Callers also validate the checkout root
// and approved source endpoints before reading project files.
func ValidateGitLabBinding(ctx context.Context, dir string, project projectidentity.Descriptor) error {
	if err := project.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	want, err := gitLabBinding(project)
	if err != nil {
		return err
	}
	// Disk integrity: only repository-local metadata authorizes existing bytes.
	// Global config, includes and a fresh API lookup cannot adopt an unbound root.
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "config", "--local", "--no-includes", "--get-all", gitLabBindingKey).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return fmt.Errorf("%w: GitLab checkout %s has no project identity binding", ErrInvalid, dir)
	}
	if err != nil {
		return fmt.Errorf("read GitLab checkout identity at %s: %w", dir, err)
	}
	// Disk integrity: conflicting, malformed or duplicate bindings cannot select
	// another repository, even when its namespace and origin URL are identical.
	if string(out) != want+"\n" {
		return fmt.Errorf("%w: GitLab checkout %s has a conflicting project identity binding", ErrInvalid, dir)
	}
	return nil
}

func bindGitLabCheckout(ctx context.Context, project projectidentity.Descriptor, dir string) error {
	binding, err := gitLabBinding(project)
	if err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, "git", "-C", dir, "config", "--local", "--no-includes", gitLabBindingKey, binding).Run(); err != nil {
		return fmt.Errorf("record GitLab checkout identity at %s: %w", dir, err)
	}
	return ValidateGitLabBinding(ctx, dir, project)
}
