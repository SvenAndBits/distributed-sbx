package vm

import (
	"strings"
	"testing"
)

func TestSetupPhaseReadsAsTheOperatorSeesIt(t *testing.T) {
	if got, want := SetupPhase(2, 5, "pnpm install"), "setup 2/5: pnpm install"; got != want {
		t.Errorf("SetupPhase(2, 5, …) = %q, want %q", got, want)
	}
}

func TestTailKeepsTheEnd(t *testing.T) {
	var tl tail
	written := strings.Repeat("a", tailBytes) + "the end"
	// In chunks, because that is how it arrives from the guest.
	for i := 0; i < len(written); i += 7 {
		end := min(i+7, len(written))
		tl.add([]byte(written[i:end]))
	}

	got := tl.String()
	if len(got) != tailBytes {
		t.Fatalf("tail is %d bytes, want %d", len(got), tailBytes)
	}
	if !strings.HasSuffix(got, "the end") {
		t.Errorf("tail ends %q, want it to end with the last thing written", got[len(got)-16:])
	}
}

func TestBoundTrimsOneEnormousChunk(t *testing.T) {
	chunk := []byte(strings.Repeat("x", tailBytes*2) + "!")
	got := bound(chunk)
	if len(got) != tailBytes {
		t.Fatalf("bound gave %d bytes, want %d", len(got), tailBytes)
	}
	if !strings.HasSuffix(got, "!") {
		t.Error("bound kept the start of the chunk rather than its end")
	}
	if short := []byte("short"); bound(short) != "short" {
		t.Error("bound trimmed a chunk that fits")
	}
}

func TestReportIsSafeWithNobodyWatching(t *testing.T) {
	var nobody ProgressFunc
	nobody.report(PhaseCloning, "")

	var seen []Progress
	watcher := ProgressFunc(func(p Progress) { seen = append(seen, p) })
	watcher.report(PhaseCloning, "chunk")
	if len(seen) != 1 || seen[0].Phase != PhaseCloning || seen[0].Output != "chunk" {
		t.Errorf("reported %v, want one cloning report carrying the chunk", seen)
	}
}

func TestQuoteSaysWhenThereWasNoOutput(t *testing.T) {
	if got := quote("  \n "); got != "no output" {
		t.Errorf("quote of blank output = %q, want %q", got, "no output")
	}
	if got := quote("\nboom\n"); got != "boom" {
		t.Errorf("quote = %q, want %q", got, "boom")
	}
}
