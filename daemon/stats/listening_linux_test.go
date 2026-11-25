package stats

import (
	"os"
	"strconv"
	"testing"
)

func TestReadListeningRejectsMalformedRows(t *testing.T) {
	for i, row := range []string{
		"0: 0100007F:1F90 00000000:0000 0A\n",
		"0: 0100007F:1F90 00000000:0000 0A 0 0 0 0 0 invalid\n",
		"0: invalid 00000000:0000 0A 0 0 0 0 0 123\n",
	} {
		path := t.TempDir() + "/tcp" + strconv.Itoa(i)
		if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := readListening(path, "tcp", map[uint64]Port{}); err == nil {
			t.Errorf("accepted malformed socket row: %q", row)
		}
	}
	if err := readListening(t.TempDir()+"/tcp", "tcp", map[uint64]Port{}); err == nil {
		t.Error("missing IPv4 socket table was accepted")
	}
}
