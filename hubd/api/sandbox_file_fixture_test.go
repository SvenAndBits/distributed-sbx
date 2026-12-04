package api_test

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// sandboxFileFixture is the checkout state deliberately supplied by a scripted
// node. Its callers still have to choose to implement the raw-file endpoint.
func sandboxFileFixture(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/sandbox-file") {
		return false
	}
	if r.URL.Query().Get("dir") == "" || requestedProject(r).Validate() != nil {
		http.Error(w, "the hub must name the checkout and repository", http.StatusBadRequest)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\n")})
	return true
}
