package sandbox

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestCatalogTokenResponseOmission(t *testing.T) {
	const catalog = `
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/token
      inject: [{domain: api.acme.dev, scheme: bearer}]
      fields: {access: access_token, refresh: refresh_token}
      omitTokenResponseFields: %s
`
	for _, tt := range []struct {
		name, fields, wantError string
	}{
		{name: "extra field", fields: "[id_token]"},
		{name: "duplicate", fields: "[id_token, id_token]", wantError: "distinct nonblank"},
		{name: "blank", fields: `[" "]`, wantError: "distinct nonblank"},
		{name: "access field", fields: "[access_token]", wantError: "already a substituted token field"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := strings.Replace(catalog, "%s", tt.fields, 1)
			got, err := testCatalogDocument(t, body)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("catalog validation = %v, want %q", err, tt.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Services["acme"].OAuth.OmitTokenResponseFields, []string{"id_token"}) {
				t.Fatal("catalog lost the omission policy")
			}
			var doc map[string]any
			if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
				t.Fatal(err)
			}
			schema := loadSchema(t, "services.schema.json")
			walkDocument(t, "services.yaml", doc, schema, schema)
		})
	}
}

// TestServicesSchemaAcceptsTheShippedCatalog checks every key in the embedded
// document against the published schema. The Go validator alone would bless a
// catalog the schema cannot describe — as the three `refused` entries once were.
func TestServicesSchemaAcceptsTheShippedCatalog(t *testing.T) {
	var doc map[string]any
	if err := yaml.Unmarshal(defaultServices, &doc); err != nil {
		t.Fatal(err)
	}
	services, ok := doc["services"].(map[string]any)
	if !ok || len(services) == 0 {
		t.Fatal("precondition: the shipped catalog must have services to check")
	}

	schema := loadSchema(t, "services.schema.json")
	walkDocument(t, "services.default.yaml", doc, schema, schema)
}
