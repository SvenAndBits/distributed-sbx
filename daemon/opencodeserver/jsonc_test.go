package opencodeserver

import (
	"encoding/json"
	"testing"
)

func TestMaskJSONC(t *testing.T) {
	input := []byte("{\n  // a \"comment\"\n  \"url\": \"http://x/*y*/\", /* block\n */ \"list\": [1, 2,],\n}")
	masked := MaskJSONC(input)
	if len(masked) != len(input) {
		t.Fatalf("masking changed the length: %q", masked)
	}
	var document struct {
		URL  string `json:"url"`
		List []int  `json:"list"`
	}
	if err := json.Unmarshal(masked, &document); err != nil {
		t.Fatalf("masked JSONC does not parse: %v: %q", err, masked)
	}
	if document.URL != "http://x/*y*/" || len(document.List) != 2 {
		t.Fatalf("string contents were masked: %+v", document)
	}
	if comments := MaskJSONCComments(input); json.Valid(comments) {
		t.Fatalf("comment masking also removed trailing commas: %q", comments)
	}
	if unterminated := []byte(`{"a": 1} /* open`); json.Valid(MaskJSONC(unterminated)) {
		t.Fatal("an unterminated block comment parsed")
	}
}
