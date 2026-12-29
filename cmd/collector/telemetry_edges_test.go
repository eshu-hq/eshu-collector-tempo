// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	collector "github.com/eshu-hq/eshu-collector-tempo"
	"github.com/eshu-hq/eshu-collector-tempo/tempo"
)

type cancelOnCollectClient struct {
	cancel context.CancelFunc
}

func (c cancelOnCollectClient) CollectObservedMetadata(
	ctx context.Context, _ tempo.TargetConfig,
) (tempo.CollectionResult, error) {
	c.cancel()
	return tempo.CollectionResult{}, ctx.Err()
}

func decodeJSONLines(t *testing.T, raw []byte) []map[string]any {
	t.Helper()

	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(trimmed, "\n")
	out := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("stderr line is not valid JSON: %v\n%s", err, line)
		}
		out = append(out, rec)
	}
	return out
}

func claimJSONWithMaxResultBytes(t *testing.T, maxResultBytes int, deadline time.Time) string {
	t.Helper()

	raw, err := json.Marshal(collector.Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim: sdk.Claim{
			ComponentID:   collector.ComponentID,
			InstanceID:    "tempo-primary",
			CollectorKind: collector.CollectorKind,
			SourceSystem:  collector.CollectorKind,
			Scope:         sdk.Scope{ID: "tempo:trace:example-prod", Kind: "trace_source"},
			SourceRunID:   "run-1",
			GenerationID:  "tempo:generation-9",
			WorkItemID:    "work-1",
			FencingToken:  "7",
			Attempt:       1,
			Deadline:      deadline,
			ConfigHandle:  "component-config:tempo",
		},
		Contract: collector.Contract(),
		Config: map[string]any{
			"targets": []any{map[string]any{
				"provider":               "tempo",
				"scope_id":               "tempo:trace:example-prod",
				"instance_id":            "tempo-example",
				"base_url":               "https://tempo.example.test",
				"token_env":              "TEMPO_TOKEN",
				"tenant_id_env":          "TEMPO_TENANT",
				"resource_limit":         float64(50),
				"max_tag_values_per_tag": float64(20),
				"enabled":                true,
				"lookback":               "1h",
			}},
			"limits": map[string]any{
				"maxRecordsPerClaim":  float64(50000),
				"maxPayloadBytes":     float64(1048576),
				"maxResultBytes":      float64(maxResultBytes),
				"claimTimeoutSeconds": float64(300),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestRunEnforcesMaxResultBytesAfterTelemetryAttachment(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	fixedNow := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return fixedNow }
	snap := richSnapshot()
	snap.ObservedAt = fixedNow

	env := map[string]string{
		"TEMPO_TOKEN":  "CANARY-BUDGET-TOKEN",
		"TEMPO_TENANT": "CANARY-BUDGET-TENANT",
	}

	// Measure exact encoded sizes with and without Result.Telemetry.
	var probeOut, probeErr bytes.Buffer
	probeReq := claimJSONWithMaxResultBytes(t, collector.DefaultMaxResultBytes, fixedNow.Add(time.Hour))
	if err := runWithOptions(
		context.Background(),
		[]string{"--sdk-stdio"},
		strings.NewReader(probeReq),
		&probeOut,
		&probeErr,
		getenv(env),
		nowFn,
		stubFactory(snap),
		claimOptions{disableGlobalProviders: true},
	); err != nil {
		t.Fatalf("probe runWithOptions() error = %v", err)
	}
	withTelemetryBytes := len(bytes.TrimRight(probeOut.Bytes(), "\n"))
	var probeRes sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(probeOut.Bytes()), &probeRes); err != nil {
		t.Fatalf("unmarshal probe result: %v", err)
	}
	if probeRes.Telemetry == nil {
		t.Fatal("probe result.Telemetry = nil, want populated telemetry")
	}
	probeRes.Telemetry = nil
	withoutTelemetryRaw, err := json.Marshal(probeRes)
	if err != nil {
		t.Fatalf("marshal result without telemetry: %v", err)
	}
	withoutTelemetryBytes := len(withoutTelemetryRaw)
	if withTelemetryBytes <= withoutTelemetryBytes {
		t.Fatalf("expected telemetry to grow result size: with=%d without=%d", withTelemetryBytes, withoutTelemetryBytes)
	}

	// Choose a cap strictly between without-telemetry and with-telemetry sizes.
	tightBudget := withoutTelemetryBytes + (withTelemetryBytes-withoutTelemetryBytes)/2
	if tightBudget < withoutTelemetryBytes || tightBudget >= withTelemetryBytes {
		t.Fatalf("invalid tightBudget=%d for without=%d with=%d", tightBudget, withoutTelemetryBytes, withTelemetryBytes)
	}

	var stdout, stderr bytes.Buffer
	tightReq := claimJSONWithMaxResultBytes(t, tightBudget, fixedNow.Add(time.Hour))
	if err := runWithOptions(
		context.Background(),
		[]string{"--sdk-stdio"},
		strings.NewReader(tightReq),
		&stdout,
		&stderr,
		getenv(env),
		nowFn,
		stubFactory(snap),
		claimOptions{disableGlobalProviders: true},
	); err != nil {
		t.Fatalf("tight-budget runWithOptions() error = %v", err)
	}

	encodedOut := bytes.TrimRight(stdout.Bytes(), "\n")
	if len(encodedOut) > tightBudget {
		t.Fatalf("encoded stdout = %d bytes, exceeds maxResultBytes=%d", len(encodedOut), tightBudget)
	}
	var result sdk.Result
	if err := json.Unmarshal(encodedOut, &result); err != nil {
		t.Fatalf("unmarshal tight-budget stdout: %v", err)
	}
	validateFullResult(t, result)
	if len(result.Facts) == 0 {
		t.Fatal("facts were dropped; expected facts to survive within budget")
	}
	if result.Telemetry != nil {
		t.Fatalf("result.Telemetry = %+v, want nil when telemetry exceeds maxResultBytes", result.Telemetry)
	}

	records := decodeJSONLines(t, stderr.Bytes())
	var droppedRec map[string]any
	for _, rec := range records {
		if rec["event_name"] == "collector.telemetry_dropped_over_budget" {
			droppedRec = rec
		}
	}
	if droppedRec == nil {
		t.Fatalf("stderr missing collector.telemetry_dropped_over_budget record:\n%s", stderr.String())
	}
	if droppedRec["severity_text"] != "WARN" {
		t.Errorf("dropped record severity_text = %v, want WARN", droppedRec["severity_text"])
	}
	if droppedRec["max_result_bytes"] != float64(tightBudget) {
		t.Errorf("max_result_bytes = %v, want %d", droppedRec["max_result_bytes"], tightBudget)
	}
	if droppedRec["encoded_bytes"] != float64(withTelemetryBytes) {
		t.Errorf("encoded_bytes = %v, want %d", droppedRec["encoded_bytes"], withTelemetryBytes)
	}
	if cnt, ok := droppedRec["counter_count"].(float64); !ok || cnt <= 0 {
		t.Errorf("counter_count = %v, want > 0", droppedRec["counter_count"])
	}
	if cnt, ok := droppedRec["histogram_count"].(float64); !ok || cnt <= 0 {
		t.Errorf("histogram_count = %v, want > 0", droppedRec["histogram_count"])
	}
	for _, secret := range []string{"CANARY-BUDGET-TOKEN", "CANARY-BUDGET-TENANT", "tempo.example.test"} {
		if strings.Contains(stderr.String(), secret) {
			t.Fatalf("stderr leaked %q: %s", secret, stderr.String())
		}
	}
}

func TestRunRedactsHostileProtocolVersionAndCollectorKindOnStderr(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	base := claimJSON(t, "tempo:trace:example-prod")
	cases := []struct {
		name   string
		canary string
		mutate func(map[string]any, string)
	}{
		{
			name:   "hostile protocol_version",
			canary: "CANARY-HOSTILE-PROTO-999",
			mutate: func(m map[string]any, canary string) {
				m["protocol_version"] = canary
			},
		},
		{
			name:   "hostile contract.protocol_version",
			canary: "CANARY-HOSTILE-CONTRACT-PROTO-999",
			mutate: func(m map[string]any, canary string) {
				m["contract"].(map[string]any)["protocol_version"] = canary
			},
		},
		{
			name:   "hostile claim.collector_kind",
			canary: "CANARY-HOSTILE-COLLECTOR-KIND-999",
			mutate: func(m map[string]any, canary string) {
				m["claim"].(map[string]any)["collector_kind"] = canary
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal([]byte(base), &doc); err != nil {
				t.Fatal(err)
			}
			tc.mutate(doc, tc.canary)
			mutated, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}

			var stdout, stderr bytes.Buffer
			runErr := runWithOptions(
				context.Background(),
				[]string{"--sdk-stdio"},
				bytes.NewReader(mutated),
				&stdout,
				&stderr,
				getenv(serveEnv()),
				time.Now,
				stubFactory(fixtureSnapshot()),
				claimOptions{disableGlobalProviders: true},
			)
			if runErr == nil {
				t.Fatalf("%s: runWithOptions() error = nil, want non-nil", tc.name)
			}
			if stdout.Len() != 0 {
				t.Fatalf("%s: stdout was non-empty on parse failure: %s", tc.name, stdout.String())
			}
			if strings.Contains(runErr.Error(), tc.canary) {
				t.Fatalf("%s: error leaked canary %q: %v", tc.name, tc.canary, runErr)
			}
			if strings.Contains(stderr.String(), tc.canary) {
				t.Fatalf("%s: stderr leaked canary %q: %s", tc.name, tc.canary, stderr.String())
			}
			rec := decodeSingleJSONLine(t, stderr.Bytes())
			if rec["event_name"] != "collector.parse_request_failed" {
				t.Errorf("event_name = %v, want collector.parse_request_failed", rec["event_name"])
			}
			if rec["severity_text"] != "ERROR" {
				t.Errorf("severity_text = %v, want ERROR", rec["severity_text"])
			}
		})
	}
}

func TestRunExportsTelemetryWhenContextCanceled(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sr := tracetest.NewSpanRecorder()
	var stdout, stderr bytes.Buffer
	env := map[string]string{
		"TEMPO_TOKEN":  "token-value",
		"TEMPO_TENANT": "tenant-value",
	}
	reqJSON := claimJSONWithTrace(t, nil, time.Now().UTC().Add(time.Hour))
	cancelFactory := func(tempo.TargetConfig) (tempo.EvidenceClient, error) {
		return cancelOnCollectClient{cancel: cancel}, nil
	}

	if err := runWithOptions(
		ctx,
		[]string{"--sdk-stdio"},
		strings.NewReader(reqJSON),
		&stdout,
		&stderr,
		getenv(env),
		time.Now,
		cancelFactory,
		claimOptions{
			disableGlobalProviders: true,
			spanProcessor:          sr,
		},
	); err != nil {
		t.Fatalf("runWithOptions(canceled ctx) error = %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("expected test context to have been canceled during collection")
	}

	var result sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &result); err != nil {
		t.Fatalf("unmarshal stdout: %v", err)
	}
	validateFullResult(t, result)
	if result.Telemetry == nil {
		t.Fatal("result.Telemetry = nil after context cancellation, want exported telemetry")
	}
	seen := map[string]bool{}
	for _, c := range result.Telemetry.Counters {
		seen[c.Name] = true
	}
	for _, h := range result.Telemetry.Histograms {
		seen[h.Name] = true
	}
	if !seen[tempo.MetricProviderRequestsTotal] || !seen[tempo.MetricFetchDurationSeconds] {
		t.Fatalf("result.Telemetry missing fetch metrics after cancel: %+v", result.Telemetry)
	}
	if strings.Contains(stderr.String(), "collector.telemetry_collect_failed") {
		t.Fatalf("stderr unexpectedly reported telemetry collection failure on canceled ctx:\n%s", stderr.String())
	}
	if len(sr.Ended()) != 3 {
		t.Fatalf("ended spans = %d, want 3 after cancel shutdown", len(sr.Ended()))
	}
}
