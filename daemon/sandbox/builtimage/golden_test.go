package builtimage

import (
	"path/filepath"
	"testing"
)

func TestGoldenHolderSurvivesTopicRelease(t *testing.T) {
	index := &Index{Path: filepath.Join(t.TempDir(), FileName)}
	if err := index.Add("topic", "digest", "built:ref"); err != nil {
		t.Fatal(err)
	}
	ref, held, err := index.Acquire(t.Context(), "golden:key", "digest")
	if err != nil || !held || ref != "built:ref" {
		t.Fatalf("%s %v %v", ref, held, err)
	}
	if err := index.Release(t.Context(), "topic", func(string) error {
		t.Error("topic deletion removed the builder's image")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var removed []string
	if err := index.Release(t.Context(), "golden:key", func(ref string) error {
		removed = append(removed, ref)
		return nil
	}); err != nil || len(removed) != 1 || removed[0] != ref {
		t.Fatalf("%v %v", removed, err)
	}
	if _, held, err := index.Acquire(t.Context(), "golden:key", "digest"); err != nil || held {
		t.Fatalf("%v %v", held, err)
	}
}
