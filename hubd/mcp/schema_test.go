package mcp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSchemaRequest(t *testing.T) {
	type request struct {
		Name    string            `json:"name"`
		Enabled bool              `json:"enabled"`
		Count   int               `json:"count,omitempty"`
		Note    *string           `json:"note"`
		Labels  map[string]string `json:"labels,omitempty"`
		Args    []string          `json:"args,omitempty"`
		At      time.Time         `json:"at"`
		Raw     json.RawMessage   `json:"raw,omitempty"`
		Ignored string            `json:"-"`
	}
	got, err := Schema(reflect.TypeFor[request]())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"additionalProperties":false,"properties":{"args":{"items":{"type":"string"},"type":"array"},"at":{"format":"date-time","type":"string"},"count":{"type":"integer"},"enabled":{"type":"boolean"},"labels":{"additionalProperties":{"type":"string"},"type":"object"},"name":{"type":"string"},"note":{"anyOf":[{"type":"string"},{"type":"null"}]},"raw":{}},"required":["name","enabled","at"],"type":"object"}`
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != want {
		t.Fatalf("schema = %s, want %s", encoded, want)
	}
}

func TestSchemaEmbeddedRequest(t *testing.T) {
	type Common struct {
		Name string `json:"name"`
	}
	type request struct {
		Common
		Other string `json:"other,omitempty"`
	}
	got, err := Schema(reflect.TypeFor[request]())
	if err != nil {
		t.Fatal(err)
	}
	properties := got["properties"].(map[string]any)
	if len(properties) != 2 || properties["name"] == nil || properties["other"] == nil {
		t.Fatalf("embedded properties = %#v", properties)
	}
	if !reflect.DeepEqual(got["required"], []string{"name"}) {
		t.Fatalf("required = %#v", got["required"])
	}
}

func TestSchemaRejectsUnsupportedRequests(t *testing.T) {
	type recursive struct {
		Next *recursive `json:"next"`
	}
	for _, tt := range []struct {
		typeOf reflect.Type
		part   string
	}{
		{reflect.TypeFor[recursive](), "recursive"},
		{reflect.TypeFor[map[int]string](), "non-string keys"},
		{reflect.TypeFor[chan string](), "unsupported"},
	} {
		t.Run(tt.typeOf.String(), func(t *testing.T) {
			_, err := Schema(tt.typeOf)
			if err == nil || !strings.Contains(err.Error(), tt.part) {
				t.Fatalf("error = %v, want %q", err, tt.part)
			}
		})
	}
}

func TestSchemaByteSlicesAndArraysMatchJSONEncoding(t *testing.T) {
	for _, tt := range []struct {
		name   string
		typeOf reflect.Type
		want   string
	}{
		{"slice", reflect.TypeFor[[]byte](), `{"contentEncoding":"base64","type":"string"}`},
		{"array", reflect.TypeFor[[2]byte](), `{"items":{"type":"integer"},"type":"array"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Schema(tt.typeOf)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(got)
			if err != nil || string(encoded) != tt.want {
				t.Fatalf("schema = %s, error %v, want %s", encoded, err, tt.want)
			}
		})
	}
}

func TestSchemaNullableEnvironmentValues(t *testing.T) {
	got, err := Schema(reflect.TypeFor[map[string]*string]())
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(got)
	want := `{"additionalProperties":{"anyOf":[{"type":"string"},{"type":"null"}]},"type":"object"}`
	if err != nil || string(encoded) != want {
		t.Fatalf("schema = %s, error %v, want %s", encoded, err, want)
	}
}
