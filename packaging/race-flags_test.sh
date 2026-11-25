#!/usr/bin/env bash
# Verify the Makefile's upstream exemption still detects races in our packages.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
printf 'module raceprobe\n\ngo 1.26\n' > "$tmp/go.mod"
cat > "$tmp/race_test.go" <<'GO'
package raceprobe

import (
	"runtime"
	"sync"
	"testing"
)

func TestRace(t *testing.T) {
	var count int
	var workers sync.WaitGroup
	workers.Add(2)
	for range 2 {
		go func() {
			defer workers.Done()
			for range 10000 {
				count++
			}
		}()
	}
	workers.Wait()
	runtime.KeepAlive(count)
}
GO

# Use the actual shared command: shell word splitting would corrupt quoted gcflags.
status=0
make -s --no-print-directory -C "$root" \
  --eval='race-flag-probe:; cd "$(RACE_TEST_DIR)" && $(GO_RACE) -count=1 .' \
  MODE=performance RACE=1 RACE_TEST_DIR="$tmp" race-flag-probe > "$tmp/output" 2>&1 || status=$?
if [ "$status" -eq 0 ] || ! grep -q 'WARNING: DATA RACE' "$tmp/output"; then
  cat "$tmp/output" >&2
  echo 'race-flags_test: the shared Go race flags must report the deliberate race' >&2
  exit 1
fi

# Use a package inside the root module so the real SQLite driver and all its
# dependencies resolve through the project's go.mod/go.sum, without copied pins.
sqlite_tmp="$(mktemp -d "$root/.race-flag-probe.XXXXXX")"
trap 'rm -rf "$tmp" "$sqlite_tmp"' EXIT
cat > "$sqlite_tmp/sqlite_test.go" <<'GO'
package raceprobe

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

func TestSQLiteLinkedConcurrentJSON(t *testing.T) {
	// Distinct types exercise first-use reflect and JSON caches rather than
	// repeatedly reading entries initialized before the concurrent work.
	const typeCount = 100
	types := make([]reflect.Type, typeCount)
	for i := range types {
		types[i] = reflect.StructOf([]reflect.StructField{{
			Name: "Value",
			Type: reflect.TypeFor[int](),
			Tag:  reflect.StructTag(fmt.Sprintf(`json:"value%d"`, i)),
		}})
	}
	start := make(chan struct{})
	var workers sync.WaitGroup
	const workerCount = 64
	for range workerCount {
		workers.Go(func() {
			<-start
			for i, typ := range types {
				value := reflect.New(typ)
				value.Elem().Field(0).SetInt(int64(i))
				encoded, err := json.Marshal(value.Interface())
				if err != nil {
					t.Error(err)
					return
				}
				if want := fmt.Sprintf(`{"value%d":%d}`, i, i); string(encoded) != want {
					t.Errorf("JSON = %s, want %s", encoded, want)
				}
			}
		})
	}
	close(start)
	workers.Wait()
}
GO

# A clean concurrent workload must stay race-free even with SQLite linked in.
# Uninstrumented generic atomic code from the driver can otherwise be selected
# binary-wide, removing synchronization visible to the race detector.
make -s --no-print-directory -C "$root" \
  --eval='sqlite-race-flag-probe:; $(GO_RACE) -count=1 "$(RACE_TEST_DIR)"' \
  MODE=performance RACE=1 RACE_TEST_DIR="$sqlite_tmp" sqlite-race-flag-probe
