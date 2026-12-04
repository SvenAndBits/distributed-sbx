package httpapi

import (
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// topicVaultTerraform renders the IAM Terraform for the sandbox guest's topic
// and answers with each file's configured terraform.output path and content.
// hubd composes the topic's current effective configuration and takes the
// operator email from its Google connection; the caller writes the files. The
// topic comes from the Vault bearer alone, as on every guest Vault route.
// hubd's refusals (no project, no configuration, an invalid configuration, no
// outputs, no Google connection, a topic of another node) reach the caller with
// hubd's status and message unchanged.
func (s *Server) topicVaultTerraform(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	files, err := s.Node.TopicVaultTerraform(r.Context(), vaultBearer(r))
	if errors.Is(err, node.ErrVaultUnauthorized) {
		s.vaultFailure(w, err)
		return
	}
	s.terraformResult(w, files, err)
}

func (s *Server) terraformResult(w http.ResponseWriter, files []vault.TerraformFile, err error) {
	var refusal *hublink.ResponseError
	switch {
	case err == nil:
		s.respond(w, http.StatusOK, vault.TerraformResult{Files: files})
	case errors.As(err, &refusal) && refusal.Problem != "":
		s.fail(w, refusal.StatusCode, errors.New(refusal.Problem))
	case errors.As(err, &refusal): // A refusal without a JSON message keeps hubd's status.
		s.fail(w, refusal.StatusCode, err)
	default:
		s.fail(w, http.StatusServiceUnavailable, err)
	}
}
