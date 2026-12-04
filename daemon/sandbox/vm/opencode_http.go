package vm

import (
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// OpenCodeGuestHTTPConfig sets the native V2 provider setting on a decoded guest
// config, after composing operator/project settings. Call only for guest config.
// The native schema is providers.<id>.settings.transport = "http". Provider,
// model and variant settings merge later in that order, so all three selected
// provider levels must constrain transport. Every other setting is retained.
func OpenCodeGuestHTTPConfig(config map[string]any, grants []sandbox.OAuthGrant) error {
	if config == nil {
		return errors.New("OpenCode guest configuration must be an object")
	}
	selected := map[string]bool{}
	for _, grant := range grants {
		if grant.OAuth.OpenCode != nil {
			id := grant.OAuth.OpenCode.Integration
			if id == "openai" || id == "xai" {
				selected[id] = true
			}
		}
	}
	if len(selected) == 0 {
		return nil
	} // No selected HTTP-only integration changes this document.
	providers, err := configObject(config, "providers")
	if err != nil {
		return err
	}
	for id := range selected {
		provider, err := configObject(providers, id)
		if err != nil {
			return fmt.Errorf("OpenCode providers.%s: %w", id, err)
		}
		if err := forceHTTP(provider); err != nil {
			return fmt.Errorf("OpenCode providers.%s: %w", id, err)
		}
		if raw, present := provider["models"]; present {
			models, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("OpenCode providers.%s.models must be an object", id)
			}
			for _, raw := range models {
				model, ok := raw.(map[string]any)
				if !ok {
					return fmt.Errorf("OpenCode providers.%s model must be an object", id)
				}
				if err := forceHTTP(model); err != nil {
					return err
				}
				if raw, present := model["variants"]; present {
					variants, ok := raw.([]any)
					if !ok {
						return errors.New("OpenCode model variants must be an array")
					}
					for _, raw := range variants {
						variant, ok := raw.(map[string]any)
						if !ok {
							return errors.New("OpenCode model variant must be an object")
						}
						if err := forceHTTP(variant); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func configObject(parent map[string]any, key string) (map[string]any, error) {
	if raw, present := parent[key]; present {
		object, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an object", key)
		}
		return object, nil
	}
	object := map[string]any{}
	parent[key] = object
	return object, nil
}

func forceHTTP(entry map[string]any) error {
	settings, err := configObject(entry, "settings")
	if err != nil {
		return err
	}
	settings["transport"] = "http"
	return nil
}
