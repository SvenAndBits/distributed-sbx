package claudecredentials

import (
	"errors"
	"testing"
)

func TestClaudeNativeSafeErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		status int
		locked bool
		kind   Failure
	}{
		{-25300, false, Missing},
		{-25299, false, Conflict},
		{-25302, false, Malformed},
		{-25308, false, Denied},
		{-25315, false, Denied},
		{-25293, false, Denied},
		{-128, false, Denied},
		{-25308, true, Locked},
		{-25300, true, Locked},
		{-25291, false, Unavailable},
		{-1, false, Unavailable},
	} {
		err := nativeError(tc.status, tc.locked)
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != tc.kind || failure.Status != tc.status {
			t.Fatalf("status=%d locked=%v error=%v", tc.status, tc.locked, err)
		}
	}
}
