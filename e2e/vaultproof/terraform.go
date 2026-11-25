package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A dependency on the real issued-token expiry defers the second Google read
// until after credentials have expired within the SAME terraform apply process.
const terraformConfig = `
terraform {
  required_providers {
    google = { source = "hashicorp/google", version = "8.10.0" }
  }
  backend "gcs" {}
}
variable "project" { type = string }
variable "location" { type = string }
variable "repository" { type = string }
variable "proof_executable" { type = string }
provider "google" { project = var.project }
data "google_artifact_registry_repository" "before" {
  project = var.project
  location = var.location
  repository_id = var.repository
}
resource "terraform_data" "expiry" {
  input = data.google_artifact_registry_repository.before.id
  provisioner "local-exec" {
    command = "\"${var.proof_executable}\" wait-for-expiry"
  }
}
data "google_artifact_registry_repository" "after" {
  depends_on = [terraform_data.expiry]
  project = var.project
  location = var.location
  repository_id = var.repository
}
output "repository" { value = data.google_artifact_registry_repository.after.id }
`

func proveTerraform(ctx context.Context, root, project, bucket, repository string, sources []*source, envs [][]string) error {
	parts := strings.Split(repository, "/")
	if len(parts) != 3 || !strings.HasSuffix(parts[0], "-docker.pkg.dev") {
		return errors.New("terraform proof requires host/project/repository Artifact Registry path")
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate expiry proof executable: %w", err)
	}
	for index := range sources {
		folder := filepath.Join(root, fmt.Sprintf("terraform-%d", index))
		if err := os.Mkdir(folder, 0o700); err != nil {
			return fmt.Errorf("create Terraform root: %w", err)
		}
		if err := os.WriteFile(filepath.Join(folder, "main.tf"), []byte(terraformConfig), 0o600); err != nil {
			return fmt.Errorf("write Terraform fixture: %w", err)
		}
		vars, err := json.Marshal(map[string]string{
			"project": project, "repository": parts[2], "location": strings.TrimSuffix(parts[0], "-docker.pkg.dev"), "proof_executable": executable,
		})
		if err != nil {
			return fmt.Errorf("encode Terraform fixture variables: %w", err)
		}
		if err := os.WriteFile(filepath.Join(folder, "proof.auto.tfvars.json"), vars, 0o600); err != nil {
			return fmt.Errorf("write Terraform fixture variables: %w", err)
		}
		prefix := filepath.Base(root) + fmt.Sprintf("/profile-%d", index)
		if err := terraform(ctx, folder, envs[index], "init", "-input=false", "-no-color", "-backend-config=bucket="+bucket, "-backend-config=prefix="+prefix); err != nil {
			return err
		}
	}
	applyCtx, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan error, len(sources))
	for index, s := range sources {
		go func() {
			folder := filepath.Join(root, fmt.Sprintf("terraform-%d", index))
			if err := terraform(applyCtx, folder, envs[index], "apply", "-auto-approve", "-input=false", "-no-color"); err != nil {
				results <- err
				return
			}
			s.mu.Lock()
			renewed := s.waitGeneration > 0 && s.issued > s.waitGeneration
			s.mu.Unlock()
			if !renewed {
				results <- fmt.Errorf("terraform did not renew %s", s.account)
				return
			}
			fmt.Printf("Terraform provider and GCS backend completed across real expiry: %s\n", s.account)
			results <- nil
		}()
	}
	var failure error
	for range sources {
		if err := <-results; err != nil && failure == nil {
			failure = err
			stop()
		}
	}
	if failure != nil {
		return failure
	}
	fmt.Println("PASS: concurrent Terraform applies, Google provider and GCS backend with real credential expiry")
	return nil
}

func terraform(ctx context.Context, folder string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "terraform", args...)
	cmd.Dir = folder
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		// The fixture contains no token-valued data sources or outputs, and
		// credentialEnv removes TF_LOG so HTTP authorization cannot enter logs.
		return fmt.Errorf("terraform %s: %w\n%s", args[0], err, output)
	}
	return nil
}

func waitForExpiry() error {
	endpoint := os.Getenv("DISTRIBUTED_VAULT_PROOF_ENDPOINT")
	if endpoint == "" {
		return errors.New("expiry proof requires its credential endpoint")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/proof/expiry", nil)
	if err != nil {
		return fmt.Errorf("construct expiry request: %w", err)
	}
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("read issued-token expiry: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	var issued struct{ ExpiresAt time.Time }
	if err := json.NewDecoder(response.Body).Decode(&issued); err != nil {
		return fmt.Errorf("decode issued-token expiry: %w", err)
	}
	if response.StatusCode != http.StatusOK || !issued.ExpiresAt.After(time.Now()) {
		return errors.New("the expiry proof must begin with a live issued token")
	}
	const expiryMargin = 2 * time.Second
	timer := time.NewTimer(time.Until(issued.ExpiresAt.Add(expiryMargin)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return fmt.Errorf("wait for issued-token expiry: %w", ctx.Err())
	}
	fmt.Println("Original Google token has expired; continuing the same Terraform apply.")
	return nil
}
