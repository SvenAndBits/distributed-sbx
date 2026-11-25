package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type bindingTestBody struct {
	Name string            `json:"name"`
	Env  map[string]string `json:"env,omitempty"`
}

func TestMCPBindingMapsFlatArguments(t *testing.T) {
	t.Parallel()
	tool, err := Bind(Tool{Name: "rename"}, Binding{
		Pattern: "PATCH /api/topics/{topicId}", Body: reflect.TypeFor[bindingTestBody](),
		Query: map[string]reflect.Type{"count": reflect.TypeFor[int](), "enabled": reflect.TypeFor[bool](), "tag": reflect.TypeFor[[]string]()}, CallerTopicDefault: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := tool.Request(context.Background(), json.RawMessage(`{"name":"new","env":{"A":"value"},"count":3,"enabled":false,"tag":["a&b","c"]}`), "caller")
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodPatch || req.URL.Path != "/api/topics/caller" {
		t.Fatalf("request = %s %s", req.Method, req.URL)
	}
	q := req.URL.Query()
	if q.Get("count") != "3" || q.Get("enabled") != "false" || !reflect.DeepEqual(q["tag"], []string{"a&b", "c"}) {
		t.Fatalf("query = %v", q)
	}
	var body bindingTestBody
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Name != "new" || body.Env["A"] != "value" {
		t.Fatalf("body = %+v", body)
	}
	properties := tool.InputSchema["properties"].(map[string]any)
	if properties["count"].(map[string]any)["type"] != "integer" || properties["enabled"].(map[string]any)["type"] != "boolean" {
		t.Fatalf("schema = %#v", tool.InputSchema)
	}
	for _, name := range tool.InputSchema["required"].([]string) {
		if name == "topicId" {
			t.Fatal("defaulted topic is required")
		}
	}
}

func TestMCPBindingRejectsInvalidArguments(t *testing.T) {
	t.Parallel()
	tool, err := Bind(Tool{Name: "rename"}, Binding{Pattern: "PATCH /api/topics/{topicId}", Body: reflect.TypeFor[bindingTestBody](), Query: map[string]reflect.Type{"count": reflect.TypeFor[int]()}})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`null`, `[]`, `{"topicId":"x"} {}`, `{"name":"x"}`, `{"topicId":4}`, `{"topicId":".."}`, `{"topicId":"x/y"}`, `{"topicId":"x","unknown":true}`, `{"topicId":"x","count":"3"}`, `{"topicId":"x","count":null}`, `{"topicId":"x","name":[]}`} {
		t.Run(args, func(t *testing.T) {
			if _, err := tool.Request(context.Background(), json.RawMessage(args), "caller"); err == nil {
				t.Fatalf("accepted %s", args)
			}
		})
	}
}

func TestMCPBindingEscapesPathsWithoutChangingRoute(t *testing.T) {
	t.Parallel()
	tool, err := Bind(Tool{Name: "project"}, Binding{Pattern: "GET /api/project-config/{repo...}"})
	if err != nil {
		t.Fatal(err)
	}
	req, err := tool.Request(context.Background(), json.RawMessage(`{"repo":"org/name ?#%"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/project-config/{repo...}", func(_ http.ResponseWriter, r *http.Request) {
		if r.PathValue("repo") != "org/name ?#%" {
			t.Errorf("repo = %q", r.PathValue("repo"))
		}
	})
	// API catalog tests also exercise the real handler over loopback HTTP.
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("route did not match: %d", response.Code)
	}
	if req.URL.RawQuery != "" || req.URL.Fragment != "" {
		t.Fatalf("unescaped URL = %s", req.URL)
	}
	for _, repo := range []string{"../name", "org//name", "org/./name", "/name", "org/"} {
		args, _ := json.Marshal(map[string]string{"repo": repo})
		if _, err := tool.Request(context.Background(), args, ""); err == nil {
			t.Errorf("accepted repo %q", repo)
		}
	}
}

func TestMCPBindingDefaultsBodyTopicAndPreservesArguments(t *testing.T) {
	t.Parallel()
	type request struct {
		TopicID string            `json:"topicId"`
		Harness string            `json:"harness"`
		Args    []string          `json:"args"`
		Cwd     string            `json:"cwd"`
		Env     map[string]string `json:"env"`
	}
	tool, err := Bind(Tool{Name: "continue"}, Binding{Pattern: "POST /api/continue/{archiveId}", Body: reflect.TypeFor[request](), CallerTopicDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range []string{"omitted", "", "host-target"} {
		values := map[string]any{"archiveId": "archive", "harness": "opencode", "args": []string{"--flag"}, "cwd": "/host/work", "env": map[string]string{"CUSTOM": "value"}}
		if topic != "omitted" {
			values["topicId"] = topic
		}
		args, _ := json.Marshal(values)
		req, err := tool.Request(context.Background(), args, "caller")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		var body request
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		want := topic
		if want == "omitted" {
			want = "caller"
		}
		if body.TopicID != want || body.Cwd != "/host/work" || body.Env["CUSTOM"] != "value" || strings.Join(body.Args, "") != "--flag" {
			t.Fatalf("body = %+v", body)
		}
	}
}

func TestMCPBindingMetadataDoesNotReachTheAgent(t *testing.T) {
	t.Parallel()
	tool, err := Bind(Tool{Name: "get", DefaultLevel: "allow"}, Binding{Pattern: "GET /api/hub"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(tool)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "/api/hub") || strings.Contains(string(raw), "Binding") {
		t.Fatalf("binding leaked: %s", raw)
	}
	if !strings.Contains(string(raw), `"inputSchema"`) || strings.Contains(string(raw), `"info"`) {
		t.Fatalf("metadata = %s", raw)
	}
}
