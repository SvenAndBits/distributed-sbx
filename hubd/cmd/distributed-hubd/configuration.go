package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func (o options) configuration() (map[string]string, error) {
	values := map[string]string{
		"DISTRIBUTED_PUBLIC_URL":       o.publicURL,
		"DISTRIBUTED_ORIGINS":          strings.Join(o.origins, ","),
		"DISTRIBUTED_RELAY_HOST":       o.relay.Host,
		"DISTRIBUTED_RELAY_SCHEME":     o.relay.Scheme,
		"DISTRIBUTED_GITHUB_API":       o.githubAPI,
		"DISTRIBUTED_GITHUB_WEB":       o.githubWeb,
		"DISTRIBUTED_GITHUB_CLIENT_ID": o.githubClientID,
		"DISTRIBUTED_REGISTRY_ORIGINS": strings.Join(o.registryOrigins, ","),
	}
	// These settings are public deployment metadata. Credentials in a URL are
	// refused before recording or displaying even an unaccepted desired value.
	for key, value := range values {
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("%s must not contain control characters", key)
		}
		if strings.ContainsAny(value, "@?#") {
			return nil, fmt.Errorf("%s must not contain credentials, query parameters or fragments", key)
		}
		values[key] = store.CanonicalConfigurationValue(key, value)
	}
	return values, nil
}

func (o *options) applyConfiguration(values map[string]string) {
	o.publicURL = values["DISTRIBUTED_PUBLIC_URL"]
	o.origins = list(values["DISTRIBUTED_ORIGINS"])
	o.relay = relay.Config{Host: values["DISTRIBUTED_RELAY_HOST"], Scheme: values["DISTRIBUTED_RELAY_SCHEME"]}
	o.githubAPI = values["DISTRIBUTED_GITHUB_API"]
	o.githubWeb = values["DISTRIBUTED_GITHUB_WEB"]
	o.githubClientID = values["DISTRIBUTED_GITHUB_CLIENT_ID"]
	o.registryOrigins = list(values["DISTRIBUTED_REGISTRY_ORIGINS"])
}

func validateConfiguration(values map[string]string) error {
	var o options
	o.applyConfiguration(values)
	if err := (auth.Config{Origins: o.origins}).Check(); err != nil {
		return fmt.Errorf("browser origins: %w", err)
	}
	if err := o.relay.Check(o.publicURL, o.origins); err != nil {
		return fmt.Errorf("relay configuration: %w", err)
	}
	if _, err := registryOrigins(o.registryOrigins); err != nil {
		return err
	}
	for _, key := range []string{"DISTRIBUTED_PUBLIC_URL", "DISTRIBUTED_GITHUB_API", "DISTRIBUTED_GITHUB_WEB"} {
		value := values[key]
		if value == "" && key == "DISTRIBUTED_PUBLIC_URL" {
			continue
		}
		u, err := url.Parse(value)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%s must be an http or https URL without credentials, query or fragment", key)
		}
	}
	return nil
}
