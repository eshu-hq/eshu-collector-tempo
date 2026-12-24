// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"os"
	"testing"
)

// TestRequestExampleDecodes proves the committed request.example.json
// quickstart fixture parses as a valid host request and its embedded
// activation config resolves to one enabled Tempo target. The fixture
// points at a local Tempo (http://127.0.0.1:3200) with no token, so no
// credential environment is needed.
func TestRequestExampleDecodes(t *testing.T) {
	t.Parallel()

	file, err := os.Open("request.example.json")
	if err != nil {
		t.Fatalf("open request.example.json: %v", err)
	}
	defer func() { _ = file.Close() }()

	request, err := ParseRequest(file)
	if err != nil {
		t.Fatalf("ParseRequest(request.example.json) error = %v", err)
	}
	if request.Claim.CollectorKind != CollectorKind {
		t.Fatalf("CollectorKind = %q, want %q", request.Claim.CollectorKind, CollectorKind)
	}

	parsed, err := parseSettings(request.Config, func(string) string { return "" })
	if err != nil {
		t.Fatalf("parseSettings(request.example.json config) error = %v", err)
	}
	if len(parsed.targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(parsed.targets))
	}
	target := parsed.targets[0]
	if target.ScopeID != request.Claim.Scope.ID {
		t.Fatalf("target ScopeID = %q, want claim scope %q", target.ScopeID, request.Claim.Scope.ID)
	}
	if !target.Enabled {
		t.Fatal("example target is disabled, want enabled")
	}
	if target.BaseURL != "http://127.0.0.1:3200" {
		t.Fatalf("BaseURL = %q, want http://127.0.0.1:3200", target.BaseURL)
	}
}
