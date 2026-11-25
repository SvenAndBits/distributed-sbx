package vaultexec

import "strings"

// commandEnvironment preserves HOME and ordinary tool settings. These Google,
// Terraform Google-provider and GCS-backend overrides can outrank explicit ADC
// or select a different identity; explicit flags/provider blocks remain the
// command author's responsibility.
func commandEnvironment(inherited []string, adc, cloudConfig, project string) []string {
	env := make([]string, 0, len(inherited)+8)
	for _, entry := range inherited {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS", "GOOGLE_CLOUD_KEYFILE_JSON", "GCLOUD_KEYFILE_JSON",
			"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_ACCESS_TOKEN", "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT", "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT_DELEGATES",
			"GOOGLE_BACKEND_CREDENTIALS", "GOOGLE_BACKEND_ACCESS_TOKEN", "GOOGLE_BACKEND_IMPERSONATE_SERVICE_ACCOUNT", "GOOGLE_BACKEND_IMPERSONATE_SERVICE_ACCOUNT_DELEGATES",
			"GCS_CREDENTIALS", "GCS_ACCESS_TOKEN", "GCS_IMPERSONATE_SERVICE_ACCOUNT", "GCS_IMPERSONATE_SERVICE_ACCOUNT_DELEGATES",
			"CLOUDSDK_CONFIG", "CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT", "CLOUDSDK_CORE_PROJECT",
			"GOOGLE_PROJECT", "GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT", "GCP_PROJECT", "GOOGLE_CLOUD_QUOTA_PROJECT":
			continue
		}
		// Defends the selected identity from gcloud property environment overrides,
		// including token files, impersonation, disabled auth and credential overrides.
		if strings.HasPrefix(key, "CLOUDSDK_AUTH_") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "GOOGLE_APPLICATION_CREDENTIALS="+adc,
		"CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE="+adc, "CLOUDSDK_CONFIG="+cloudConfig)
	if project != "" {
		env = append(env, "GOOGLE_CLOUD_PROJECT="+project, "GOOGLE_PROJECT="+project,
			"GCLOUD_PROJECT="+project, "GCP_PROJECT="+project, "CLOUDSDK_CORE_PROJECT="+project)
	}
	return env
}
