// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

func stringReader(s string) *strings.Reader { return strings.NewReader(s) }

// marshalRequestForTest returns one valid stdio request document.
func marshalRequestForTest() (string, error) {
	raw, err := json.Marshal(Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim: sdk.Claim{
			ComponentID:   ComponentID,
			InstanceID:    "tempo-primary",
			CollectorKind: CollectorKind,
			SourceSystem:  CollectorKind,
			Scope:         sdk.Scope{ID: "tempo:trace:example-prod", Kind: "trace_source"},
			SourceRunID:   "run-1",
			GenerationID:  "tempo:generation-9",
			WorkItemID:    "work-1",
			FencingToken:  "7",
			Attempt:       1,
			Deadline:      time.Now().Add(time.Hour).UTC(),
			ConfigHandle:  "component-config:tempo",
		},
		Contract: Contract(),
		Config:   map[string]any{},
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// TestParseRequestAcceptsMinimalValidRequest proves the documented wire shape
// decodes, including the DisallowUnknownFields-tolerant empty config.
func TestParseRequestAcceptsMinimalValidRequest(t *testing.T) {
	t.Parallel()

	base, err := marshalRequestForTest()
	if err != nil {
		t.Fatal(err)
	}
	request, err := ParseRequest(stringReader(base))
	if err != nil {
		t.Fatalf("ParseRequest() error = %v", err)
	}
	if request.Claim.InstanceID != "tempo-primary" {
		t.Fatalf("InstanceID = %q, want tempo-primary", request.Claim.InstanceID)
	}
}

// TestParseRequestTrimsProtocolVersionWhitespace proves ParseRequest preserves
// whitespace-tolerant protocol_version matching through stdio.RequireProtocol
// while still rejecting foreign padded versions.
func TestParseRequestTrimsProtocolVersionWhitespace(t *testing.T) {
	t.Parallel()

	base, err := marshalRequestForTest()
	if err != nil {
		t.Fatal(err)
	}
	padded := strings.Replace(
		base,
		`"`+sdk.ProtocolVersionV1Alpha1+`"`,
		`"  `+sdk.ProtocolVersionV1Alpha1+`  "`,
		1,
	)
	if padded == base {
		t.Fatal("protocol_version replacement did not mutate fixture")
	}
	request, err := ParseRequest(stringReader(padded))
	if err != nil {
		t.Fatalf("ParseRequest(padded protocol_version) error = %v", err)
	}
	if request.Claim.InstanceID != "tempo-primary" {
		t.Fatalf("InstanceID = %q, want tempo-primary", request.Claim.InstanceID)
	}

	foreign := strings.Replace(
		base,
		`"`+sdk.ProtocolVersionV1Alpha1+`"`,
		`"  other/v9  "`,
		1,
	)
	if _, err := ParseRequest(stringReader(foreign)); err == nil || !strings.Contains(err.Error(), "protocol_version") {
		t.Fatalf("ParseRequest(padded foreign protocol_version) error = %v, want protocol_version rejection", err)
	}
}

// TestParseRequestHandlesTraceContext proves valid W3C trace_context decodes
// and propagates through SDKRequest, while malformed trace_context fails closed
// without echoing untrusted input.
func TestParseRequestHandlesTraceContext(t *testing.T) {
	t.Parallel()

	const wantTP = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	const wantTS = "eshu=1"

	raw, err := json.Marshal(Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim: sdk.Claim{
			ComponentID:   ComponentID,
			InstanceID:    "tempo-primary",
			CollectorKind: CollectorKind,
			SourceSystem:  CollectorKind,
			Scope:         sdk.Scope{ID: "tempo:trace:example-prod", Kind: "trace_source"},
			SourceRunID:   "run-1",
			GenerationID:  "tempo:generation-9",
			WorkItemID:    "work-1",
			FencingToken:  "7",
			Attempt:       1,
			Deadline:      time.Now().Add(time.Hour).UTC(),
			ConfigHandle:  "component-config:tempo",
		},
		Contract: Contract(),
		Config:   map[string]any{},
		TraceContext: &sdk.TraceContext{
			Traceparent: wantTP,
			Tracestate:  wantTS,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := ParseRequest(stringReader(string(raw)))
	if err != nil {
		t.Fatalf("ParseRequest(valid trace_context) error = %v", err)
	}
	sdkReq := req.SDKRequest()
	if sdkReq.TraceContext == nil || sdkReq.TraceContext.Traceparent != wantTP || sdkReq.TraceContext.Tracestate != wantTS {
		t.Fatalf("SDKRequest().TraceContext = %+v, want (%q, %q)", sdkReq.TraceContext, wantTP, wantTS)
	}

	const badSecret = "bad-secret-traceparent-value"
	badRaw := strings.Replace(string(raw), wantTP, badSecret, 1)
	_, err = ParseRequest(stringReader(badRaw))
	if err == nil {
		t.Fatal("ParseRequest(invalid traceparent) error = nil, want rejection")
	}
	if strings.Contains(err.Error(), badSecret) {
		t.Fatalf("ParseRequest(invalid traceparent) leaked input in error: %v", err)
	}
}

// TestParseRequestRedactsProtocolAndCollectorKindErrors proves untrusted
// protocol_version, contract.protocol_version, and claim.collector_kind values
// never leak into error messages while preserving the underlying cause on the
// error chain.
func TestParseRequestRedactsProtocolAndCollectorKindErrors(t *testing.T) {
	t.Parallel()

	base, err := marshalRequestForTest()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		canary  string
		wantMsg string
		mutate  func(map[string]any, string)
	}{
		{
			name:    "protocol_version",
			canary:  "CANARY-PROTO-SECRET-1",
			wantMsg: "protocol_version is unsupported",
			mutate: func(doc map[string]any, canary string) {
				doc["protocol_version"] = canary
			},
		},
		{
			name:    "contract.protocol_version",
			canary:  "CANARY-CONTRACT-PROTO-SECRET-2",
			wantMsg: "contract protocol_version is unsupported",
			mutate: func(doc map[string]any, canary string) {
				doc["contract"].(map[string]any)["protocol_version"] = canary
			},
		},
		{
			name:    "claim.collector_kind",
			canary:  "CANARY-COLLECTOR-KIND-SECRET-3",
			wantMsg: "claim.collector_kind is unsupported",
			mutate: func(doc map[string]any, canary string) {
				doc["claim"].(map[string]any)["collector_kind"] = canary
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var doc map[string]any
			if err := json.Unmarshal([]byte(base), &doc); err != nil {
				t.Fatal(err)
			}
			tc.mutate(doc, tc.canary)
			mutated, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ParseRequest(stringReader(string(mutated)))
			if err == nil {
				t.Fatalf("ParseRequest(%s) error = nil, want rejection", tc.name)
			}
			if err.Error() != tc.wantMsg {
				t.Fatalf("ParseRequest(%s) error = %q, want %q", tc.name, err.Error(), tc.wantMsg)
			}
			if strings.Contains(err.Error(), tc.canary) {
				t.Fatalf("ParseRequest(%s) error leaked canary %q: %v", tc.name, tc.canary, err)
			}
			var redacted redactedError
			if !errors.As(err, &redacted) || redacted.Unwrap() == nil {
				t.Fatalf("ParseRequest(%s) did not wrap underlying cause in redactedError: %v", tc.name, err)
			}
		})
	}
}
