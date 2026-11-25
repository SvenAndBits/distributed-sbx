package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/protocol"
	"go.yaml.in/yaml/v4"
)

var errSandboxConfiguration = errors.New("sandbox configuration")

// errNoSandboxConfiguration wraps under errSandboxConfiguration: a project
// topic whose checkout and hub layer both declare nothing.
var errNoSandboxConfiguration = errors.New("no sandbox configuration in the checkout or hub")

type checkoutReadKey struct{}

type checkoutReadRequest struct {
	operation string
	topic     string
	started   bool
}

// effectiveConfig reads the checkout on its owning node and composes both
// layers at the command boundary.
func (a *API) effectiveConfig(ctx context.Context, topic store.Topic) (*protocol.EffectiveSandboxConfig, protocol.SandboxFile, error) {
	node, connected := a.Nodes.Get(topic.NodeID)
	if !connected {
		return nil, protocol.SandboxFile{}, errNodeAway
	}
	return a.effectiveConfigOnNode(ctx, topic, node)
}

func (a *API) effectiveConfigOnNode(ctx context.Context, topic store.Topic, node nodes.Connected) (*protocol.EffectiveSandboxConfig, protocol.SandboxFile, error) {
	return a.composeConfigOnNode(ctx, topic, node, false)
}

func (a *API) composeConfigOnNode(ctx context.Context, topic store.Topic, node nodes.Connected, retainBuild bool) (*protocol.EffectiveSandboxConfig, protocol.SandboxFile, error) {
	source, err := a.topicRepositorySource(ctx, topic, false)
	if err != nil {
		return nil, protocol.SandboxFile{}, err
	}
	return a.composeSourceConfigOnNode(ctx, topic, node, retainBuild, source, nil)
}

func (a *API) composeSourceConfigOnNode(ctx context.Context, topic store.Topic, node nodes.Connected, retainBuild bool, source *protocol.RepositorySource, continuation func() error) (*protocol.EffectiveSandboxConfig, protocol.SandboxFile, error) {
	var file protocol.SandboxFile
	project, err := a.projectDescriptor(ctx, topic.ProjectID)
	if err != nil {
		return nil, file, err
	}
	// Ad-hoc sandboxes have no checkout layer and must not read a host directory.
	if topic.ProjectID != 0 {
		if err := a.readSourceConfigFile(ctx, node, topic, source, continuation, &file); err != nil {
			var response nodeResponseError
			if errors.As(err, &response) {
				return nil, file, fmt.Errorf("%w: read checkout file: %w", errSandboxConfiguration, err)
			}
			return nil, file, fmt.Errorf("read checkout file: %w", err)
		}
	}
	hub, err := a.sandboxHubConfig(ctx, topic)
	// A checkout-only project can be probed before this hub has a project row.
	if err != nil && !errors.Is(err, store.ErrProjectNotFound) {
		return nil, file, fmt.Errorf("%w: read hub layer: %w", errSandboxConfiguration, err)
	}
	var base, layer []byte
	if file.Present {
		base = file.Bytes
	}
	if hub.Present {
		layer = []byte(hub.YAML)
	}
	// Projects require an explicit declaration; ad-hoc sandboxes always offer defaults.
	if topic.ProjectID != 0 && !file.Present && !hub.Present {
		return nil, file, fmt.Errorf("%w: %w", errSandboxConfiguration, errNoSandboxConfiguration)
	}
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		return nil, file, fmt.Errorf("%w: %w", errSandboxConfiguration, err)
	}
	// Repository services are selected before validating either configuration layer.
	if topic.ProjectID != 0 {
		catalog, err = catalog.ForProject(project)
		if err != nil {
			return nil, file, fmt.Errorf("%w: select project service: %w", errSandboxConfiguration, err)
		}
	}
	var retained *sandbox.Config
	var recipe *protocol.SandboxDockerfile
	if hub.DockerfileEnabled {
		recipe = &protocol.SandboxDockerfile{Bytes: []byte(hub.Dockerfile)}
	}
	if retainBuild {
		applied, err := a.Store.AppliedSandboxConfig(ctx, topic.ID)
		if err != nil {
			return nil, file, fmt.Errorf("read applied build declaration: %w", err)
		}
		state, _, err := a.Store.Lifecycle(ctx, topic.ID)
		if err != nil {
			return nil, file, fmt.Errorf("read retained environment generation: %w", err)
		}
		if applied != nil && applied.ResourceGeneration == state.ResourceGeneration {
			// The applied configuration of this environment generation is a
			// validated runtime baseline, whether a build established it or a
			// Restart did. Reuse does not establish build history; promotion
			// keeps a Restart baseline's BuildKnown false.
			retained, err = sandbox.DecodeAppliedConfig(applied.Stamp.YAML)
			if err != nil {
				return nil, file, fmt.Errorf("decode applied build declaration: %w", err)
			}
			recipe = applied.Stamp.Dockerfile
		} else {
			// No boot of this environment generation has succeeded with a
			// pinned configuration, so there is no provable build declaration.
			// Retain the recorded execution profile and exclude any newly
			// selected companion.
			declaration, err := sandbox.Merge(base, layer)
			if err != nil {
				return nil, file, fmt.Errorf("%w: %w", errSandboxConfiguration, err)
			}
			retained = &sandbox.Config{Harnesses: state.Profile.Harnesses}
			if state.Profile.Image != "" || state.Profile.Dockerfile != "" {
				var build *sandbox.Build
				if state.Profile.Dockerfile != "" {
					build = &sandbox.Build{Dockerfile: state.Profile.Dockerfile}
					// The profile records only the recipe path. Preserve the
					// remaining current declaration so an unchanged build keeps its
					// admission hash; it still proves no build history.
					if declaration.Build != nil {
						copy := *declaration.Build
						copy.Dockerfile = state.Profile.Dockerfile
						build = &copy
					}
				}
				profileYAML, err := yaml.Marshal(struct {
					Image     string         `yaml:"image,omitempty"`
					Build     *sandbox.Build `yaml:"build,omitempty"`
					Harnesses []string       `yaml:"harnesses,omitempty"`
				}{Image: state.Profile.Image, Build: build, Harnesses: state.Profile.Harnesses})
				if err != nil {
					return nil, file, fmt.Errorf("encode recorded execution profile: %w", err)
				}
				retained, err = sandbox.Merge(nil, profileYAML)
				if err != nil {
					return nil, file, fmt.Errorf("decode recorded execution profile: %w", err)
				}
				// Profiles store evaluated references, while admission hashes
				// include declarations. Restart retains the recorded
				// profile and resolved image even when expressions travel here.
				if state.Profile.Image != "" && !declaration.Image.IsZero() {
					retained.Image = declaration.Image
				}
			}
			// An empty profile path is unknown, not proof of no build. A
			// matching hash proves the runtime declaration only; it never
			// establishes build inputs or selects a new companion.
			runtimeHash, _, recorded, err := a.Store.TopicProvenance(ctx, topic.ID)
			if err != nil {
				return nil, file, fmt.Errorf("read recorded runtime baseline: %w", err)
			}
			if recorded {
				// An unchanged validated declaration
				// preserves the existing runtime hash despite the absent profile path.
				// Invalid or changed desired build fields use the profile-only
				// fallback above until an explicit Restart establishes runtime state.
				candidate, composeErr := sandbox.Compose(base, layer, catalog)
				if composeErr == nil && slices.Equal(candidate.Harnesses, state.Profile.Harnesses) {
					encoded, err := yaml.Marshal(candidate)
					if err != nil {
						return nil, file, fmt.Errorf("encode current declaration: %w", err)
					}
					hash, err := sandbox.EffectiveRuntimeConfigHash(encoded, nil)
					if err != nil {
						return nil, file, fmt.Errorf("hash current declaration: %w", err)
					}
					if hash == runtimeHash {
						retained = candidate
					}
				}
			}
			recipe = nil
		}
	}
	var cfg *sandbox.Config
	switch {
	case retained != nil:
		cfg, err = sandbox.ComposeRetainingBuild(base, layer, catalog, retained)
	case topic.ImageTag != "":
		cfg, err = sandbox.ComposeForImage(base, layer, catalog, defaultImageHarnesses(topic.ImageTag))
	default:
		// A pre-topic probe has no selected version. It returns the
		// declaration, which the dialog checks against the selected pin.
		cfg, err = sandbox.Compose(base, layer, catalog)
	}
	if err != nil {
		return nil, file, fmt.Errorf("%w: %w", errSandboxConfiguration, err)
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, file, fmt.Errorf("%w: encode effective config: %w", errSandboxConfiguration, err)
	}
	if recipe != nil {
		if cfg.Build == nil {
			return nil, file, fmt.Errorf("%w: companion requires build.dockerfile", errSandboxConfiguration)
		}
		// Retained snapshots must keep their original recipe destination; a
		// malformed durable stamp cannot be repaired by changing its path.
		if recipe.Path != "" && recipe.Path != cfg.Build.Dockerfile {
			return nil, file, fmt.Errorf("%w: applied companion path does not match build.dockerfile", errSandboxConfiguration)
		}
		recipe = &protocol.SandboxDockerfile{Path: cfg.Build.Dockerfile, Bytes: recipe.Bytes}
	}
	hash, err := sandbox.EffectiveRuntimeConfigHash(encoded, recipe)
	if err != nil {
		return nil, file, fmt.Errorf("%w: hash effective config: %w", errSandboxConfiguration, err)
	}
	stamp := &protocol.EffectiveSandboxConfig{YAML: encoded, Dockerfile: recipe, RuntimeConfigHash: hash, HubGeneration: hub.Generation, HubAllow: []string{}}
	if file.Present {
		sum := sha256.Sum256(file.Bytes)
		stamp.FileHash = hex.EncodeToString(sum[:])
	}
	if hub.Present {
		declaration, err := sandbox.Merge(nil, layer)
		if err != nil {
			return nil, file, fmt.Errorf("%w: read hub allow rules: %w", errSandboxConfiguration, err)
		}
		stamp.HubAllow = append(stamp.HubAllow, declaration.Network.Allow...)
	}
	return stamp, file, nil
}

// sandboxHubConfig selects the sole ad-hoc layer or the project's hub layer.
// The common shape keeps generation and allow-rule handling identical.
func (a *API) sandboxHubConfig(ctx context.Context, topic store.Topic) (store.ProjectConfig, error) {
	if topic.ProjectID == 0 {
		cfg, err := a.Store.AdhocSandboxConfig(ctx)
		if err != nil {
			return store.ProjectConfig{}, fmt.Errorf("read ad-hoc sandbox configuration: %w", err)
		}
		return store.ProjectConfig{YAML: cfg.YAML, Generation: cfg.Generation, Present: cfg.Present}, nil
	}
	cfg, err := a.Store.ProjectConfig(ctx, topic.ProjectID)
	if err != nil {
		return store.ProjectConfig{}, fmt.Errorf("read project configuration: %w", err)
	}
	return cfg, nil
}

func sandboxFilePath(topic store.Topic, project protocol.ProjectDescriptor, source *protocol.RepositorySource) string {
	path := "/topics/" + url.PathEscape(topic.ID) + "/sandbox-file?dir=" + url.QueryEscape(topic.Dir) + "&provider=" + url.QueryEscape(string(project.Provider)) + "&instance=" + url.QueryEscape(project.Instance) + "&namespace=" + url.QueryEscape(project.Namespace)
	if project.UpstreamID != nil {
		path += "&upstreamId=" + strconv.FormatInt(*project.UpstreamID, 10)
	}
	if source != nil {
		path += "&sshCloneUrl=" + url.QueryEscape(source.SSHCloneURL) + "&httpsCloneUrl=" + url.QueryEscape(source.HTTPSCloneURL)
	}
	return path
}

// Only network I/O consumes the node budget. Composition and store reads keep
// the active parent's lifetime after the response has arrived.
func (a *API) readSourceConfigFile(ctx context.Context, node nodes.Connected, topic store.Topic, source *protocol.RepositorySource, continuation func() error, file *protocol.SandboxFile) error {
	// Caller authority: no new request belongs to a stopped/replaced reconnect.
	if continuation != nil {
		if err := continuation(); err != nil {
			return err
		}
	}
	project, err := a.projectDescriptor(ctx, topic.ProjectID)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, nodeTimeout)
	path := sandboxFilePath(topic, project, source)
	lease, _ := ctx.Value(checkoutReadKey{}).(*checkoutReadRequest)
	if lease != nil {
		if err := a.Store.HoldCheckoutRead(ctx, lease.topic, lease.operation, node.Record.ID); err != nil {
			cancel()
			return fmt.Errorf("retain checkout read release: %w", err)
		}
		// A lost GET response can still leave the node holding the read lock.
		lease.started = true
		path += "&checkoutRead=" + url.QueryEscape(lease.operation)
	}
	err = a.sendJSON(callCtx, node, http.MethodGet, path, nil, file)
	cancel()
	// Caller authority: cancellation/replacement is not configuration evidence,
	// even when the file request itself returned an error response.
	if continuation != nil {
		if stopped := continuation(); stopped != nil {
			return stopped
		}
	}
	if err != nil {
		return fmt.Errorf("read checkout configuration: %w", err)
	}
	return nil
}
