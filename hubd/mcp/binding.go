package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
)

// Binding maps flat tool arguments onto an operator route. Body is the exact
// request type decoded by the handler. Query values retain their JSON types.
type Binding struct {
	Pattern            string
	Body               reflect.Type
	Query              map[string]reflect.Type
	CallerTopicDefault bool
}

// Bind derives the input schema and attaches the route metadata to a tool.
func Bind(tool Tool, binding Binding) (Tool, error) {
	properties := make(map[string]any)
	var required []string
	if binding.Body != nil {
		body, err := Schema(binding.Body)
		if err != nil {
			return Tool{}, fmt.Errorf("tool %s: %w", tool.Name, err)
		}
		fields, ok := body["properties"].(map[string]any)
		// Catalog validation: these route bindings flatten named object request bodies.
		if !ok {
			return Tool{}, fmt.Errorf("tool %s body must be a named object request", tool.Name)
		}
		for name, field := range fields {
			properties[name] = field
		}
		if names, ok := body["required"].([]string); ok {
			required = append(required, names...)
		}
	}
	for name, typ := range binding.Query {
		field, err := Schema(typ)
		if err != nil {
			return Tool{}, fmt.Errorf("tool %s query %s: %w", tool.Name, name, err)
		}
		properties[name] = field
	}
	for _, name := range pathParameters(binding.Pattern) {
		properties[name] = map[string]any{"type": "string"}
		if !binding.topicParameter(name) {
			required = append(required, name)
		}
	}
	if binding.CallerTopicDefault {
		filtered := required[:0]
		for _, name := range required {
			if !binding.topicParameter(name) {
				filtered = append(filtered, name)
			}
		}
		required = filtered
	}
	tool.InputSchema = map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		tool.InputSchema["required"] = required
	}
	tool.Binding = binding
	return tool, nil
}

func pathParameters(pattern string) []string {
	var names []string
	for _, part := range strings.Split(pattern, "/") {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			names = append(names, strings.TrimSuffix(strings.Trim(part, "{}"), "..."))
		}
	}
	return names
}

func (b Binding) topicParameter(name string) bool {
	return b.CallerTopicDefault && (name == "topicId" || name == "id" && strings.Contains(b.Pattern, "/api/topics/{id}"))
}

// Request builds only the bound operator request; callers cannot supply a URL,
// headers or method. Handler validation remains authoritative for body semantics.
func (t Tool) Request(ctx context.Context, args json.RawMessage, callerTopic string) (*http.Request, error) {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(args, &values); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	// Caller validation: null and arrays are not flat tool argument objects.
	if values == nil {
		return nil, fmt.Errorf("arguments must be an object")
	}
	properties, _ := t.InputSchema["properties"].(map[string]any)
	for name := range values {
		if _, ok := properties[name]; !ok {
			return nil, fmt.Errorf("unknown argument %q", name)
		}
	}
	b := t.Binding
	if b.CallerTopicDefault {
		for name := range properties {
			if b.topicParameter(name) {
				// Omitted topics use the caller. Explicit empty body fields keep
				// their route meaning.
				if _, ok := values[name]; !ok {
					if typ := b.Query[name]; typ != nil && typ.Kind() == reflect.Slice {
						values[name], _ = json.Marshal([]string{callerTopic})
					} else {
						values[name], _ = json.Marshal(callerTopic)
					}
				}
			}
		}
	}
	method, path, ok := strings.Cut(b.Pattern, " ")
	if !ok {
		return nil, fmt.Errorf("tool %s has no bound method", t.Name)
	}
	for _, name := range pathParameters(b.Pattern) {
		var value string
		if err := json.Unmarshal(values[name], &value); err != nil || value == "" {
			return nil, fmt.Errorf("argument %q must be a non-empty string", name)
		}
		wildcard := strings.Contains(path, "{"+name+"...}")
		parts := []string{value}
		if wildcard {
			parts = strings.Split(value, "/")
		}
		for i, part := range parts {
			// Caller validation: prevent path cleaning or segment injection changing the bound route.
			if part == "" || part == "." || part == ".." || strings.Contains(part, "/") {
				return nil, fmt.Errorf("argument %q contains an invalid path segment", name)
			}
			parts[i] = url.PathEscape(part)
		}
		placeholder := "{" + name + "}"
		if wildcard {
			placeholder = "{" + name + "...}"
		}
		path = strings.ReplaceAll(path, placeholder, strings.Join(parts, "/"))
		delete(values, name)
	}
	query := make(url.Values)
	for name, typ := range b.Query {
		raw, exists := values[name]
		if !exists {
			continue
		}
		// Caller validation: null must not silently become false, zero or an empty query.
		if bytes.Equal(raw, []byte("null")) {
			return nil, fmt.Errorf("argument %q must not be null", name)
		}
		value := reflect.New(typ)
		if err := json.Unmarshal(raw, value.Interface()); err != nil {
			return nil, fmt.Errorf("invalid argument %q: %w", name, err)
		}
		v := value.Elem()
		if v.Kind() == reflect.Slice {
			for i := 0; i < v.Len(); i++ {
				query.Add(name, fmt.Sprint(v.Index(i).Interface()))
			}
		} else {
			query.Set(name, fmt.Sprint(v.Interface()))
		}
		delete(values, name)
	}
	var body io.Reader
	if b.Body != nil {
		raw, err := json.Marshal(values)
		if err != nil {
			return nil, fmt.Errorf("encode arguments: %w", err)
		}
		decoded := reflect.New(b.Body)
		if err := json.Unmarshal(raw, decoded.Interface()); err != nil {
			return nil, fmt.Errorf("invalid request body: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, path, body)
	if err != nil {
		return nil, fmt.Errorf("build tool request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}
