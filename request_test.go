// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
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
