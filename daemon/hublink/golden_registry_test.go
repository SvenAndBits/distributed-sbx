package hublink

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func TestGoldenRegistryTokenUsesProjectRouteAndWithdrawalStatus(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/golden-registry-token" {
					t.Error("wrong golden token route")
				}
				var asked struct {
					ProjectID int64  `json:"projectId"`
					Host      string `json:"host"`
				}
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&asked); err != nil {
					t.Error(err)
				}
				if asked.ProjectID != 42 || asked.Host != "us-docker.pkg.dev" {
					t.Errorf("golden request = %+v", asked)
				}
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = io.WriteString(w, `{"accessToken":"derived"}`)
				}
			}))
			defer server.Close()
			control := &Control{client: server.Client(), baseURL: server.URL}
			token, err := control.GoldenRegistryToken(t.Context(), 42, "us-docker.pkg.dev")
			if status == http.StatusOK {
				if err != nil || token.AccessToken != "derived" {
					t.Fatalf("golden token = %+v, %v", token, err)
				}
			} else if err == nil || errors.Is(err, vault.ErrRegistryWithdrawn) != (status == http.StatusNotFound) {
				t.Fatalf("golden refusal = %v", err)
			}
		})
	}
}
