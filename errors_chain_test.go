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
// keeps the decoder error on the chain behind its redacted message.
func TestParseSettingsDecodeErrorKeepsCause(t *testing.T) {
	t.Parallel()

	_, err := parseSettings(map[string]any{"targets": "oops"}, nil)
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		t.Fatalf("errors.As(%v, *json.UnmarshalTypeError) = false, want the decoder cause", err)
	}
	if !strings.HasPrefix(err.Error(), "decode config: ") {
		t.Fatalf("error = %q, want the decode config prefix", err)
	}
}
