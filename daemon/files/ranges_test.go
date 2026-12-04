package files_test

import (
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

func TestRangeTokenUsesSizeInodeAndNanosecondTime(t *testing.T) {
	stamp := time.Unix(1_700_000_000, 123_456_789)
	first := files.RangeToken(1, 10, stamp)
	for _, got := range []string{
		files.RangeToken(2, 10, stamp),
		files.RangeToken(1, 11, stamp),
		files.RangeToken(1, 10, stamp.Add(time.Nanosecond)),
	} {
		if got == first {
			t.Errorf("token did not change: %q", got)
		}
	}
	if got := files.RangeToken(1, 10, time.Time{}); got != "" {
		t.Errorf("missing mtime token = %q", got)
	}
}
