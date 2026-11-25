// Package mcp describes the hub's agent-facing tools and their input schemas.
package mcp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// Schema derives the JSON shape of a handler's request body. Unsupported types
// fail catalog construction rather than advertising a schema the handler cannot use.
func Schema(t reflect.Type) (map[string]any, error) {
	return schema(t, make(map[reflect.Type]bool))
}

func schema(t reflect.Type, visiting map[reflect.Type]bool) (map[string]any, error) {
	if t.Kind() == reflect.Pointer {
		value, err := schema(t.Elem(), visiting)
		if err != nil {
			return nil, err
		}
		return map[string]any{"anyOf": []any{value, map[string]any{"type": "null"}}}, nil
	}
	if t == reflect.TypeFor[time.Time]() {
		return map[string]any{"type": "string", "format": "date-time"}, nil
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return map[string]any{}, nil
	}
	// Caller validation: recursive request types require an explicit adapter
	// schema, not unbounded reflection while constructing the catalog.
	if visiting[t] {
		return nil, fmt.Errorf("recursive MCP request type %s", t)
	}
	visiting[t] = true
	defer delete(visiting, t)

	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}, nil
	case reflect.Bool:
		return map[string]any{"type": "boolean"}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}, nil
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}, nil
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "contentEncoding": "base64"}, nil
		}
		items, err := schema(t.Elem(), visiting)
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "array", "items": items}, nil
	case reflect.Map:
		// Caller validation: JSON objects cannot represent non-string map keys
		// with the same shape as the handler's Go map.
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("MCP request map has non-string keys: %s", t)
		}
		value, err := schema(t.Elem(), visiting)
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "object", "additionalProperties": value}, nil
	case reflect.Struct:
		properties := make(map[string]any)
		var required []string
		for i := range t.NumField() {
			field := t.Field(i)
			if !field.IsExported() {
				continue
			}
			tag := strings.Split(field.Tag.Get("json"), ",")
			if tag[0] == "-" {
				continue
			}
			fieldType := field.Type
			if field.Anonymous && tag[0] == "" {
				for fieldType.Kind() == reflect.Pointer {
					fieldType = fieldType.Elem()
				}
			}
			value, err := schema(fieldType, visiting)
			if err != nil {
				return nil, fmt.Errorf("MCP request field %s.%s: %w", t, field.Name, err)
			}
			if field.Anonymous && tag[0] == "" {
				// Caller validation: embedded scalars have no field mapping;
				// embedded objects follow encoding/json's flattened shape.
				embedded, ok := value["properties"].(map[string]any)
				if !ok {
					return nil, fmt.Errorf("unsupported embedded MCP request field %s.%s", t, field.Name)
				}
				for name, property := range embedded {
					properties[name] = property
				}
				if names, ok := value["required"].([]string); ok && field.Type.Kind() != reflect.Pointer {
					required = append(required, names...)
				}
				continue
			}
			name := tag[0]
			if name == "" {
				name = field.Name
			}
			properties[name] = value
			optional := field.Type.Kind() == reflect.Pointer
			for _, option := range tag[1:] {
				optional = optional || option == "omitempty" || option == "omitzero"
			}
			if !optional {
				required = append(required, name)
			}
		}
		result := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			result["required"] = required
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported MCP request type %s", t)
	}
}
