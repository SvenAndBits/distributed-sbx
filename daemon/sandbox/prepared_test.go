package sandbox_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestPreparedStoreKeepsAppliedNetworkState(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "prepared")
	store := &sandbox.PreparedStore{Dir: dir}
	if _, found, err := store.Read("tpc_one"); err != nil || found {
		t.Fatalf("Read before Mark = found %v, error %v", found, err)
	}

	written, err := store.Mark("tpc_one", 4, []string{"z.example.com", "a.example.com"}, []string{})
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if written.AppliedAt.IsZero() || written.OverlayGeneration != 4 {
		t.Fatalf("Mark returned %+v", written)
	}
	if written.Version != 1 || !reflect.DeepEqual(written.OverlayAllow, []string{"a.example.com", "z.example.com"}) {
		t.Fatalf("Mark returned %+v", written)
	}
	wantFile, err := json.Marshal(written)
	if err != nil {
		t.Fatalf("marshal expected record: %v", err)
	}
	wantFile = append(wantFile, '\n')
	gotFile, err := os.ReadFile(filepath.Join(dir, "tpc_one"))
	if err != nil {
		t.Fatalf("read prepared record: %v", err)
	}
	if !reflect.DeepEqual(gotFile, wantFile) {
		t.Fatalf("prepared record = %s, want %s", gotFile, wantFile)
	}

	restarted := &sandbox.PreparedStore{Dir: dir}
	read, found, err := restarted.Read("tpc_one")
	if err != nil || !found {
		t.Fatalf("Read after restart = found %v, error %v", found, err)
	}
	if read.OverlayGeneration != 4 || len(read.OverlayAllow) != 2 ||
		read.OverlayAllow[0] != "a.example.com" || read.OverlayAllow[1] != "z.example.com" {
		t.Fatalf("applied network state = %+v", read)
	}

	if err := restarted.Clear("tpc_one"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, found, err := restarted.Read("tpc_one"); err != nil || found {
		t.Fatalf("Read after Clear = found %v, error %v", found, err)
	}
}

func TestPreparedStoreKeepsEmptyAllowNonNil(t *testing.T) {
	t.Parallel()

	store := &sandbox.PreparedStore{Dir: t.TempDir()}
	written, err := store.Mark("tpc_empty", 0, []string{}, []string{})
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if written.OverlayAllow == nil || written.FleetAllow == nil {
		t.Fatal("Mark returned a nil allow list")
	}
	read, found, err := store.Read("tpc_empty")
	if err != nil || !found {
		t.Fatalf("Read = found %v, error %v", found, err)
	}
	if read.OverlayAllow == nil || len(read.OverlayAllow) != 0 || read.FleetAllow == nil || len(read.FleetAllow) != 0 {
		t.Fatalf("Read allow = %#v, want an empty non-nil list", read.OverlayAllow)
	}
}

func TestPreparedStoreRetainsFleetBootRules(t *testing.T) {
	store := &sandbox.PreparedStore{Dir: t.TempDir()}
	rules := []string{"[2001:db8::2]:2222", "10.20.30.40:22"}
	if _, err := store.Mark("tpc_fleet", 7, []string{}, rules); err != nil {
		t.Fatal(err)
	}
	rules[0] = "mutated.example:22"
	read, found, err := store.Read("tpc_fleet")
	if err != nil || !found {
		t.Fatalf("read rules: %v, found %v", err, found)
	}
	if !reflect.DeepEqual(read.FleetAllow, []string{"10.20.30.40:22", "[2001:db8::2]:2222"}) {
		t.Fatalf("boot rules changed: %v", read.FleetAllow)
	}
}

func TestPreparedStoreDoesNotRetainCallerSlices(t *testing.T) {
	t.Parallel()

	store := &sandbox.PreparedStore{Dir: t.TempDir()}
	allow := []string{"z.example.com", "a.example.com"}
	written, err := store.Mark("tpc_isolated", 7, allow, []string{})
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	allow[0] = "caller.example.com"
	written.OverlayAllow[0] = "returned.example.com"

	read, found, err := store.Read("tpc_isolated")
	if err != nil || !found {
		t.Fatalf("Read = found %v, error %v", found, err)
	}
	if !reflect.DeepEqual(read.OverlayAllow, []string{"a.example.com", "z.example.com"}) {
		t.Fatalf("persisted allow changed through a caller slice: %v", read.OverlayAllow)
	}
}

func TestPreparedStoreRejectsInvalidRecords(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	cases := map[string]string{
		"old timestamp":        "2026-08-22T10:00:00Z\n",
		"malformed":            `{"version":1`,
		"unknown field":        `{"version":1,"appliedAt":"` + at + `","overlayGeneration":1,"overlayAllow":[],"extra":true}`,
		"trailing value":       `{"version":1,"appliedAt":"` + at + `","overlayGeneration":1,"overlayAllow":[]} {}`,
		"unsupported version":  `{"version":2,"appliedAt":"` + at + `","overlayGeneration":1,"overlayAllow":[]}`,
		"missing applied time": `{"version":1,"overlayGeneration":1,"overlayAllow":[]}`,
		"missing generation":   `{"version":1,"appliedAt":"` + at + `","overlayAllow":[]}`,
		"missing allow state":  `{"version":1,"appliedAt":"` + at + `","overlayGeneration":1}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			store := &sandbox.PreparedStore{Dir: dir}
			if err := os.WriteFile(filepath.Join(dir, "tpc_invalid"), []byte(body), 0o600); err != nil {
				t.Fatalf("write record: %v", err)
			}
			if _, found, err := store.Read("tpc_invalid"); err == nil || found {
				t.Fatalf("Read = found %v, error %v; want rejection", found, err)
			}
		})
	}
}

func TestAFenceStandsUntilTheMarkOrTheCleanupOrTheUnfence(t *testing.T) {
	t.Parallel()

	store := &sandbox.PreparedStore{Dir: filepath.Join(t.TempDir(), "prepared")}
	const topic = "tpc_fence"
	fenced := func() bool {
		t.Helper()
		got, err := store.Fenced(topic)
		if err != nil {
			t.Fatalf("Fenced: %v", err)
		}
		return got
	}
	held := func() bool {
		t.Helper()
		got, err := store.Held(topic)
		if err != nil {
			t.Fatalf("Held: %v", err)
		}
		return got
	}
	if fenced() || held() {
		t.Fatal("an empty store fences or holds the topic")
	}

	// A first preparation: fenced and held without a mark, until the mark.
	if err := store.Fence(topic); err != nil {
		t.Fatalf("Fence: %v", err)
	}
	if marked, _ := store.Prepared(topic); marked || !fenced() || !held() {
		t.Fatalf("after the fence: marked %v, fenced %v, held %v", marked, fenced(), held())
	}
	if _, err := store.Mark(topic, 0, []string{}, []string{}); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if fenced() {
		t.Fatal("the mark left the fence standing")
	}

	// A restart that failed with no setup boot left: the fence goes, the mark stays.
	if err := store.Fence(topic); err != nil {
		t.Fatalf("Fence: %v", err)
	}
	if err := store.Unfence(topic); err != nil {
		t.Fatalf("Unfence: %v", err)
	}
	if marked, _ := store.Prepared(topic); !marked || fenced() {
		t.Fatalf("after the unfence: marked %v, fenced %v", marked, fenced())
	}

	// A cleanup takes both.
	if err := store.Fence(topic); err != nil {
		t.Fatalf("Fence: %v", err)
	}
	if err := store.Clear(topic); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if fenced() || held() {
		t.Fatal("the cleanup left the fence or the mark")
	}

	// A fence is never another topic's mark: topic keys carry no dot.
	if _, err := store.Fenced("tpc.fence"); err == nil {
		t.Fatal("a topic key with a dot was accepted")
	}
}
