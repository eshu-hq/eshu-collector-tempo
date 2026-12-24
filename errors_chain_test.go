// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestParseRequestDecodeErrorKeepsCauseWithoutQuotingInput proves a decode
// failure stays redacted in its message while errors.As still reaches the
// decoder's typed error.
func TestParseRequestDecodeErrorKeepsCauseWithoutQuotingInput(t *testing.T) {
	t.Parallel()

	_, err := ParseRequest(strings.NewReader(`{"protocol_version": }`))
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		t.Fatalf("errors.As(%v, *json.SyntaxError) = false, want the decoder cause", err)
	}
	if err.Error() != "decode request: malformed JSON" {
		t.Fatalf("error = %q, want the redacted decode reason", err)
	}
}

// TestParseSettingsDecodeErrorKeepsCause proves a malformed activation config
// keeps the decoder error on the chain behind its exact redacted message,
// leaking neither raw input values nor unknown field names.
func TestParseSettingsDecodeErrorKeepsCause(t *testing.T) {
	t.Parallel()

	_, err := parseSettings(map[string]any{"targets": "SUPERSECRET_CANARY_VALUE"}, nil)
	if err == nil {
		t.Fatal("parseSettings(wrong targets type) = nil, want an error")
	}
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		t.Fatalf("errors.As(%v, *json.UnmarshalTypeError) = false, want the decoder cause", err)
	}
	const wantTypeMsg = `decode config: field "targets" has the wrong type`
	if err.Error() != wantTypeMsg {
		t.Fatalf("error = %q, want %q", err.Error(), wantTypeMsg)
	}
	if strings.Contains(err.Error(), "SUPERSECRET_CANARY_VALUE") {
		t.Fatalf("error = %q leaked canary value", err.Error())
	}

	_, err = parseSettings(map[string]any{
		"targets":           []any{validTarget()},
		"canary_secret_key": "SUPERSECRET",
	}, nil)
	if err == nil {
		t.Fatal("parseSettings(unknown field) = nil, want an error")
	}
	var redacted redactedError
	if !errors.As(err, &redacted) || redacted.Unwrap() == nil {
		t.Fatalf("errors.As(%v, redactedError) = false or nil cause, want unwrapped decoder cause", err)
	}
	const wantUnknownMsg = "decode config: unknown field"
	if err.Error() != wantUnknownMsg {
		t.Fatalf("error = %q, want %q", err.Error(), wantUnknownMsg)
	}
	if strings.Contains(err.Error(), "canary_secret_key") || strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("error = %q leaked canary key or secret value", err.Error())
	}
}
