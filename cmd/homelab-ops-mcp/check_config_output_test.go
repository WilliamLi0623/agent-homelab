package main

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

func TestCheckConfigRefusalCategories(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		err      error
		category string
		code     int
	}{
		{"missing-config", opsmcp.ErrInvalidArguments, "config", 1},
		{"filesystem", &os.PathError{Op: "open", Path: "/synthetic-private-path", Err: os.ErrPermission}, "config", 1},
		{"parser", errors.New("synthetic-private-parser-value"), "config", 1},
		{"trust", &opsmcp.ConfigError{Input: "ssh_identity"}, "ssh_identity", 1},
		{"pins", &opsmcp.ConfigError{Input: "production_pins"}, "production_pins", 1},
		{"admission", &opsmcp.AdmissionError{Reason: "client_generation"}, "client_generation", 78},
		{"unknown-admission", &opsmcp.AdmissionError{Reason: "synthetic-private-reason"}, "journal_evidence", 78},
		{"uncertain", opsmcp.ErrOutcomeUncertain, "outcome_uncertain", 78},
	} {
		t.Run(tc.name, func(t *testing.T) {
			category, code := checkConfigRefusal(fmt.Errorf("synthetic-private-wrapper: %w", tc.err))
			if category != tc.category || code != tc.code {
				t.Fatalf("category=%q code=%d", category, code)
			}
		})
	}
}
