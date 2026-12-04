package main

import (
	"io"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestFleetApprovalLifetimeDefaultsAndOverrides(t *testing.T) {
	t.Setenv("DISTRIBUTED_FLEET_APPROVAL_LIFETIME", "")
	cmd := newServeCommand(io.Discard)
	value, err := cmd.Flags().GetDuration("fleet-approval-lifetime")
	if err != nil || value != store.DefaultFleetApprovalLifetime {
		t.Fatalf("default = %s, err = %v", value, err)
	}
	t.Setenv("DISTRIBUTED_FLEET_APPROVAL_LIFETIME", "10s")
	cmd = newServeCommand(io.Discard)
	value, err = cmd.Flags().GetDuration("fleet-approval-lifetime")
	if err != nil || value.String() != "10s" {
		t.Fatalf("environment default = %s, err = %v", value, err)
	}
	if err := cmd.ParseFlags([]string{"--fleet-approval-lifetime", "20s"}); err != nil {
		t.Fatal(err)
	}
	value, err = cmd.Flags().GetDuration("fleet-approval-lifetime")
	if err != nil || value.String() != "20s" {
		t.Fatalf("flag override = %s, err = %v", value, err)
	}
}

func TestFleetApprovalLifetimeRejectsInvalidConfiguration(t *testing.T) {
	for _, value := range []string{"0s", "-1s", "91s", "not-a-duration"} {
		for _, source := range []string{"flag", "environment"} {
			t.Run(source+"/"+value, func(t *testing.T) {
				t.Setenv("DISTRIBUTED_FLEET_APPROVAL_LIFETIME", "")
				args := []string{"serve"}
				if source == "environment" {
					t.Setenv("DISTRIBUTED_FLEET_APPROVAL_LIFETIME", value)
				} else {
					args = append(args, "--fleet-approval-lifetime", value)
				}
				err := run(t.Context(), args, io.Discard, io.Discard)
				if err == nil {
					t.Fatal("invalid lifetime accepted")
				}
				want := "must be positive and at most 1m30s"
				if value == "not-a-duration" {
					want = "duration"
				}
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want %q", err, want)
				}
			})
		}
	}
}
