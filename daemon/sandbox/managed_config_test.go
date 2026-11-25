package sandbox

import "testing"

func TestProjectCannotSupplyManagedStorage(t *testing.T) {
	for _, key := range []string{"managedStorage", "managed_storage", "ManagedStorage", "docker"} {
		if _, err := Decode([]byte(key + ": {enabled: true}\n")); err == nil {
			t.Errorf("project was allowed to supply %s", key)
		}
	}
}
