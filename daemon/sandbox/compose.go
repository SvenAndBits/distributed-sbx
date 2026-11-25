package sandbox

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v4"
)

// SandboxSchema is the editor-facing schema shipped with the node.
//
//go:embed sandbox.schema.json
var SandboxSchema []byte

// HubSchema describes a layer that can supply only part of a build. The
// checkout can supply dockerfile; Compose checks the completed build.
func HubSchema() ([]byte, error) {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(SandboxSchema, &schema); err != nil {
		return nil, fmt.Errorf("decode sandbox schema: %w", err)
	}
	var build map[string]json.RawMessage
	if err := json.Unmarshal(schema.Properties["build"], &build); err != nil {
		return nil, fmt.Errorf("decode build schema: %w", err)
	}
	delete(build, "required")
	encodedBuild, err := json.Marshal(build)
	if err != nil {
		return nil, fmt.Errorf("encode build schema: %w", err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(SandboxSchema, &document); err != nil {
		return nil, fmt.Errorf("decode sandbox schema: %w", err)
	}
	schema.Properties["build"] = encodedBuild
	properties, err := json.Marshal(schema.Properties)
	if err != nil {
		return nil, fmt.Errorf("encode sandbox properties: %w", err)
	}
	document["properties"] = properties
	data, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encode hub sandbox schema: %w", err)
	}
	return data, nil
}

// Check validates a hub document without requiring a node's service catalog.
// Catalog-dependent selections are checked when the composed config is prepared.
func Check(hub []byte) error {
	cfg, err := decodeDocument(hub)
	if err != nil {
		return err
	}
	return cfg.validateFields(true)
}

// Compose merges the checkout and hub documents, then validates and resolves
// catalog services once against the effective configuration.
func Compose(file, hub []byte, catalog *Catalog) (*Config, error) {
	return ComposeRetainingBuild(file, hub, catalog, nil)
}

// ComposeRetainingBuild substitutes applied immutable declarations before
// validation and catalog expansion, so new build settings cannot affect entry.
func ComposeRetainingBuild(file, hub []byte, catalog *Catalog, applied *Config) (*Config, error) {
	return composeForImage(file, hub, catalog, applied, nil)
}

// ComposeForImage validates a fresh topic against its pinned default image or
// its custom image declaration before composing login services.
func ComposeForImage(file, hub []byte, catalog *Catalog, defaultHarnesses []string) (*Config, error) {
	// Caller validation: a missing inventory for a fresh default image is
	// an error, not the unpinned probe path.
	if defaultHarnesses == nil {
		defaultHarnesses = []string{}
	}
	return composeForImage(file, hub, catalog, nil, defaultHarnesses)
}

func composeForImage(file, hub []byte, catalog *Catalog, applied *Config, defaultHarnesses []string) (*Config, error) {
	cfg, err := Merge(file, hub)
	if err != nil {
		return nil, err
	}
	if applied != nil {
		cfg.Image, cfg.Build, cfg.Harnesses = applied.Image, applied.Build, applied.Harnesses
	}
	if err := cfg.validateFields(false); err != nil {
		return nil, err
	}
	// Probes and applied profiles are not fresh default-image selections.
	if defaultHarnesses != nil {
		if err := cfg.resolveImageHarnesses(defaultHarnesses); err != nil {
			return nil, err
		}
	}
	if err := cfg.validateServices(catalog); err != nil {
		return nil, err
	}
	if err := cfg.applyCatalog(catalog); err != nil {
		return nil, err
	}
	if err := cfg.validateRelay(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// DecodeAppliedConfig restores declaration semantics from a previously validated
// effective stamp. Canonical yaml.Marshal writes implicit baseline harnesses
// as harnesses: []; successful validation proves that this was not an explicit
// empty declaration. Custom images/builds always require a nonempty list.
// Desired documents must use Decode/Merge/Compose instead: their empty lists
// remain invalid. The stamp bytes and their pre-feature hashes are unchanged.
func DecodeAppliedConfig(raw []byte) (*Config, error) {
	cfg, err := Decode(raw)
	if err != nil {
		return nil, err
	}
	if cfg.Image.IsZero() && cfg.Build == nil && len(cfg.Harnesses) == 0 {
		cfg.Harnesses = nil
	}
	return cfg, nil
}

// Merge combines two strict sandbox documents without resolving catalog
// services. An absent hub document leaves the checkout document unchanged.
func Merge(file, hub []byte) (*Config, error) {
	base, err := decodeDocument(file)
	if err != nil {
		return nil, fmt.Errorf("file: %w", err)
	}
	if hub == nil {
		return base, nil
	}
	if _, err := decodeDocument(hub); err != nil {
		return nil, fmt.Errorf("hub: %w", err)
	}
	var left, right map[string]any
	if err := yaml.Unmarshal(file, &left); err != nil {
		return nil, fmt.Errorf("file: %w", err)
	}
	if err := yaml.Unmarshal(hub, &right); err != nil {
		return nil, fmt.Errorf("hub: %w", err)
	}
	merged := mergeObject(left, right, "")
	data, err := yaml.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("encode merged sandbox: %w", err)
	}
	cfg, err := decodeDocument(data)
	if err != nil {
		return nil, fmt.Errorf("merged sandbox: %w", err)
	}
	return cfg, nil
}

func decodeDocument(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if extra.Kind != 0 {
		return nil, errors.New("parse: multiple YAML documents")
	}
	return &cfg, nil
}

func mergeObject(base, later map[string]any, field string) map[string]any {
	out := make(map[string]any, len(base)+len(later))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range later {
		// A null does not revoke an earlier declaration; composition is additive.
		if value == nil {
			continue
		}
		path := key
		if field != "" {
			path = field + "." + key
		}
		if earlier, present := out[key]; present {
			switch old := earlier.(type) {
			case map[string]any:
				// Cache inputs are one declaration: later layers replace the set.
				if next, ok := value.(map[string]any); ok && path != "image" && path != "docker.cache" && !strings.HasPrefix(path, "build.args.") {
					out[key] = mergeObject(old, next, path)
					continue
				}
			case []any:
				if next, ok := value.([]any); ok {
					out[key] = mergeList(old, next, path)
					continue
				}
			}
		}
		out[key] = value
	}
	return out
}

func mergeList(base, later []any, field string) []any {
	result := make([]any, 0, len(base)+len(later))
	index := make(map[string]int, len(base)+len(later))
	keyed := field == "env.files" || field == "integrations.secrets" || field == "integrations.registries"
	for _, entry := range append(append([]any{}, base...), later...) {
		key := listKey(entry, field)
		if pos, exists := index[key]; exists {
			if keyed {
				result[pos] = entry
			}
			continue
		}
		index[key] = len(result)
		result = append(result, entry)
	}
	return result
}

func listKey(entry any, field string) string {
	if object, ok := entry.(map[string]any); ok {
		switch field {
		case "env.files":
			return fmt.Sprint(object["path"])
		case "integrations.secrets":
			return fmt.Sprint(object["name"])
		case "integrations.registries":
			return strings.ToLower(fmt.Sprint(object["host"]))
		}
	}
	if host, ok := entry.(string); ok && (field == "network.allow" || field == "network.silence" || strings.HasPrefix(field, "secrets.allow.") || strings.HasSuffix(field, ".network.allow")) {
		return CanonicalHost(host)
	}
	// JSON's stable map-key ordering gives structured list members a canonical key.
	encoded, err := json.Marshal(entry)
	if err != nil {
		panic(fmt.Sprintf("sandbox YAML list key: %v", err)) // YAML-decoded scalars and maps are JSON-encodable.
	}
	return string(encoded)
}

// CanonicalHost identifies equivalent hostname rules without changing the
// spelling retained in a configuration. Port 443 is the implicit default.
func CanonicalHost(entry string) string {
	host, port := SplitHost(entry)
	host = strings.ToLower(host)
	if port == "" || port == "443" {
		return host
	}
	return host + ":" + port
}
