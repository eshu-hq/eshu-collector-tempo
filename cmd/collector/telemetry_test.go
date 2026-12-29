// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract/observability"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	collector "github.com/eshu-hq/eshu-collector-tempo"
	"github.com/eshu-hq/eshu-collector-tempo/tempo"
)

type failingClient struct {
	err error
}

func (f failingClient) CollectObservedMetadata(
	context.Context, tempo.TargetConfig,
) (tempo.CollectionResult, error) {
	return tempo.CollectionResult{
		Stats: tempo.CollectionStats{Retries: 2},
	}, f.err
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("stdout broken pipe")
}

func richSnapshot() tempo.CollectionResult {
	snap := fixtureSnapshot()
	snap.Warnings = []tempo.Warning{{
		ResourceClass: tempo.ResourceClassTraceSignal,
		ResourceID:    "tag:resource.service.name",
		Reason:        tempo.WarningRateLimited,
	}}
	snap.Stats = tempo.CollectionStats{
		PagesFetched:            4,
		Signals:                 1,
		Warnings:                1,
		Redactions:              2,
		RateLimits:              1,
		Retries:                 1,
		Stale:                   1,
		HighCardinalityRejected: 3,
		Partial:                 true,
		Truncated:               true,
	}
	return snap
}

func claimJSONWithTrace(t *testing.T, tc *sdk.TraceContext, deadline time.Time) string {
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
				"maxResultBytes":      float64(3500000),
				"claimTimeoutSeconds": float64(300),
			},
		},
		TraceContext: tc,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func decodeSingleJSONLine(t *testing.T, raw []byte) map[string]any {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("stderr lines = %d, want 1:\n%s", len(lines), string(raw))
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("stderr line is not valid JSON: %v\n%s", err, lines[0])
	}
	return entry
}

func TestRunEmitsResultTelemetrySpansAndCanonicalStderrOnSuccess(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	const (
		wantTraceID  = "4bf92f3577b34da6a3ce929d0e0e4736"
		parentSpanID = "00f067aa0ba902b7"
		secretToken  = "CANARY-BEARER-SECRET-66"
		secretTenant = "CANARY-TENANT-SECRET-66"
	)

	sr := tracetest.NewSpanRecorder()
	var stdout, stderr bytes.Buffer
	env := map[string]string{
		"TEMPO_TOKEN":  secretToken,
		"TEMPO_TENANT": secretTenant,
	}
	reqJSON := claimJSONWithTrace(t, &sdk.TraceContext{
		Traceparent: "00-" + wantTraceID + "-" + parentSpanID + "-01",
		Tracestate:  "eshu=tempo",
	}, time.Now().UTC().Add(time.Hour))

	err := runWithOptions(
		context.Background(),
		[]string{"--sdk-stdio"},
		strings.NewReader(reqJSON),
		&stdout,
		&stderr,
		getenv(env),
		time.Now,
		stubFactory(richSnapshot()),
		claimOptions{
			disableGlobalProviders: true,
			spanProcessor:          sr,
		},
	)
	if err != nil {
		t.Fatalf("runWithOptions() error = %v", err)
	}

	// Verify stdout is strictly a single pure sdk.Result JSON document.
	dec := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	dec.DisallowUnknownFields()
	var result sdk.Result
	if err := dec.Decode(&result); err != nil {
		t.Fatalf("stdout decode error = %v\n%s", err, stdout.String())
	}
	if dec.More() {
		t.Fatal("stdout carried more than one JSON document")
	}
	validateFullResult(t, result)

	// Verify live Result.Telemetry carries all eshu_dp_tempo_* metrics.
	if result.Telemetry == nil {
		t.Fatal("result.Telemetry = nil, want live eshu_dp_tempo_* metrics")
	}
	seenMetrics := map[string]bool{}
	for _, c := range result.Telemetry.Counters {
		if !strings.HasPrefix(c.Name, collector.MetricsPrefix) {
			t.Errorf("counter %q missing prefix %q", c.Name, collector.MetricsPrefix)
		}
		seenMetrics[c.Name] = true
	}
	for _, h := range result.Telemetry.Histograms {
		if !strings.HasPrefix(h.Name, collector.MetricsPrefix) {
			t.Errorf("histogram %q missing prefix %q", h.Name, collector.MetricsPrefix)
		}
		seenMetrics[h.Name] = true
	}
	for _, want := range []string{
		tempo.MetricProviderRequestsTotal,
		tempo.MetricFetchDurationSeconds,
		tempo.MetricFactsEmittedTotal,
		tempo.MetricRateLimitedTotal,
		tempo.MetricRetriesTotal,
		tempo.MetricRedactionsTotal,
		tempo.MetricHighCardinalityRejectedTotal,
		tempo.MetricStaleTotal,
	} {
		if !seenMetrics[want] {
			t.Errorf("Result.Telemetry missing metric %q (seen: %v)", want, seenMetrics)
		}
	}

	// Verify spans post-shutdown via tracetest.SpanRecorder.
	ended := sr.Ended()
	if len(ended) != 3 {
		t.Fatalf("ended spans = %d, want 3 (collector.claimed_run, tempo.observe, tempo.fetch)", len(ended))
	}
	spans := map[string]sdktrace.ReadOnlySpan{}
	for _, sp := range ended {
		spans[sp.Name()] = sp
		if sp.SpanContext().TraceID().String() != wantTraceID {
			t.Errorf("span %q trace_id = %s, want %s", sp.Name(), sp.SpanContext().TraceID(), wantTraceID)
		}
		if sp.SpanContext().TraceState().Get("eshu") != "tempo" {
			t.Errorf("span %q tracestate = %q, want eshu=tempo", sp.Name(), sp.SpanContext().TraceState().String())
		}
		for _, attr := range sp.Attributes() {
			val := attr.Value.String()
			for _, secret := range []string{secretToken, secretTenant, "tempo.example.test"} {
				if strings.Contains(val, secret) {
					t.Errorf("span %q attr %q leaked %q", sp.Name(), attr.Key, secret)
				}
			}
		}
	}
	claimed := spans[telemetrycontract.SpanCollectorClaimedRun]
	observe := spans[observability.SpanTempoObserve]
	fetch := spans[observability.SpanTempoFetch]
	if claimed == nil || observe == nil || fetch == nil {
		t.Fatalf("missing expected spans: %v", spans)
	}
	if claimed.Parent().SpanID().String() != parentSpanID {
		t.Errorf("collector.claimed_run parent = %s, want %s", claimed.Parent().SpanID(), parentSpanID)
	}
	if observe.Parent().SpanID() != claimed.SpanContext().SpanID() {
		t.Errorf("tempo.observe parent = %s, want %s", observe.Parent().SpanID(), claimed.SpanContext().SpanID())
	}
	if fetch.Parent().SpanID() != observe.SpanContext().SpanID() {
		t.Errorf("tempo.fetch parent = %s, want %s", fetch.Parent().SpanID(), observe.SpanContext().SpanID())
	}

	// Verify canonical stderr JSON record on success claim.
	logEntry := decodeSingleJSONLine(t, stderr.Bytes())
	if logEntry["service_name"] != collector.ServiceName {
		t.Errorf("stderr service_name = %v, want %q", logEntry["service_name"], collector.ServiceName)
	}
	if logEntry["event_name"] != "collector.claim_completed" {
		t.Errorf("stderr event_name = %v, want collector.claim_completed", logEntry["event_name"])
	}
	if logEntry["severity_text"] != "INFO" {
		t.Errorf("stderr severity_text = %v, want INFO", logEntry["severity_text"])
	}
	if logEntry["trace_id"] != wantTraceID {
		t.Errorf("stderr trace_id = %v, want %s", logEntry["trace_id"], wantTraceID)
	}
	if logEntry["span_id"] == "" || logEntry["span_id"] == parentSpanID {
		t.Errorf("stderr span_id = %v, want active child span ID", logEntry["span_id"])
	}

	// Redaction check across stdout and stderr.
	for _, secret := range []string{secretToken, secretTenant} {
		if strings.Contains(stdout.String(), secret) {
			t.Fatalf("stdout leaked secret %q", secret)
		}
		if strings.Contains(stderr.String(), secret) {
			t.Fatalf("stderr leaked secret %q", secret)
		}
	}
	if strings.Contains(stderr.String(), "tempo.example.test") {
		t.Fatalf("stderr leaked target base URL: %s", stderr.String())
	}
}

func TestRunExtractsTraceparentFromEnvFallback(t *testing.T) {
	const (
		envTraceID = "11111111111111111111111111111111"
		envSpanID  = "2222222222222222"
	)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("TRACEPARENT", "00-"+envTraceID+"-"+envSpanID+"-01")
	t.Setenv("TRACESTATE", "vendor=env")

	sr := tracetest.NewSpanRecorder()
	var stdout, stderr bytes.Buffer
	env := map[string]string{
		"TEMPO_TOKEN":  "token-value",
		"TEMPO_TENANT": "tenant-value",
	}
	reqJSON := claimJSONWithTrace(t, nil, time.Now().UTC().Add(time.Hour))

	err := runWithOptions(
		context.Background(),
		nil,
		strings.NewReader(reqJSON),
		&stdout,
		&stderr,
		getenv(env),
		time.Now,
		stubFactory(fixtureSnapshot()),
		claimOptions{
			disableGlobalProviders: true,
			spanProcessor:          sr,
		},
	)
	if err != nil {
		t.Fatalf("runWithOptions() error = %v", err)
	}

	ended := sr.Ended()
	if len(ended) != 3 {
		t.Fatalf("ended spans = %d, want 3", len(ended))
	}
	for _, sp := range ended {
		if sp.SpanContext().TraceID().String() != envTraceID {
			t.Errorf("span %q trace_id = %s, want %s", sp.Name(), sp.SpanContext().TraceID(), envTraceID)
		}
	}
	logEntry := decodeSingleJSONLine(t, stderr.Bytes())
	if logEntry["trace_id"] != envTraceID {
		t.Errorf("stderr trace_id = %v, want %s", logEntry["trace_id"], envTraceID)
	}
}

func TestRunEmitsCanonicalStderrAndTelemetryOnFailureAndExpiredClaim(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	env := map[string]string{
		"TEMPO_TOKEN":  "secret-token-fail",
		"TEMPO_TENANT": "secret-tenant-fail",
	}

	// Provider failure path: retries + rate limit telemetry, error spans, canonical WARN log.
	sr := tracetest.NewSpanRecorder()
	var stdout, stderr bytes.Buffer
	errFactory := func(tempo.TargetConfig) (tempo.EvidenceClient, error) {
		return failingClient{
			err: tempo.ProviderHTTPError{
				Provider:   "tempo",
				StatusCode: http.StatusTooManyRequests,
				Operation:  "list_tags",
				Message:    "secret-token-fail",
			},
		}, nil
	}
	reqJSON := claimJSONWithTrace(t, nil, time.Now().UTC().Add(time.Hour))
	if err := runWithOptions(context.Background(), nil, strings.NewReader(reqJSON), &stdout, &stderr,
		getenv(env), time.Now, errFactory, claimOptions{disableGlobalProviders: true, spanProcessor: sr}); err != nil {
		t.Fatalf("runWithOptions(provider failure) error = %v", err)
	}
	var failRes sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &failRes); err != nil {
		t.Fatalf("unmarshal failure stdout: %v", err)
	}
	validateFullResult(t, failRes)
	if failRes.State != sdk.ResultRetryable {
		t.Fatalf("State = %q, want retryable", failRes.State)
	}
	if failRes.Telemetry == nil || len(failRes.Telemetry.Counters) == 0 {
		t.Fatalf("failure result.Telemetry = %+v, want fetch/rate_limited/retries counters", failRes.Telemetry)
	}
	failLog := decodeSingleJSONLine(t, stderr.Bytes())
	if failLog["severity_text"] != "WARN" || failLog["failure_class"] != tempo.FailureRateLimited {
		t.Fatalf("unexpected failure stderr log: %+v", failLog)
	}
	if strings.Contains(stderr.String(), "secret-token-fail") {
		t.Fatalf("failure stderr leaked secret: %s", stderr.String())
	}
	for _, sp := range sr.Ended() {
		if sp.Status().Code != codes.Error {
			t.Errorf("span %q status = %v, want Error", sp.Name(), sp.Status().Code)
		}
	}

	// Expired claim path: canonical stderr log + error claimed_run span.
	expSR := tracetest.NewSpanRecorder()
	var expOut, expErr bytes.Buffer
	expReq := claimJSONWithTrace(t, nil, time.Now().UTC().Add(-time.Minute))
	if err := runWithOptions(context.Background(), nil, strings.NewReader(expReq), &expOut, &expErr,
		getenv(env), time.Now, errFactory, claimOptions{disableGlobalProviders: true, spanProcessor: expSR}); err != nil {
		t.Fatalf("runWithOptions(expired) error = %v", err)
	}
	expLog := decodeSingleJSONLine(t, expErr.Bytes())
	if expLog["failure_class"] != collector.FailureClaimDeadline || expLog["event_name"] != "collector.claim_completed" {
		t.Fatalf("unexpected expired stderr log: %+v", expLog)
	}
	if len(expSR.Ended()) != 1 || expSR.Ended()[0].Status().Code != codes.Error {
		t.Fatalf("expired spans = %+v, want 1 error span", expSR.Ended())
	}

	// Stdout write failure emits canonical ERROR log on stderr.
	var writeErrBuf bytes.Buffer
	if err := runWithOptions(context.Background(), nil, strings.NewReader(reqJSON), failingWriter{}, &writeErrBuf,
		getenv(env), time.Now, stubFactory(fixtureSnapshot()), claimOptions{disableGlobalProviders: true}); err == nil {
		t.Fatal("runWithOptions(failing stdout) error = nil, want non-nil")
	}
	if !strings.Contains(writeErrBuf.String(), "collector.result_write_failed") {
		t.Fatalf("expected collector.result_write_failed in stderr, got: %s", writeErrBuf.String())
	}
}

func TestRunBoundedOTLPShutdownDoesNotStallOrFail(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			defer func(c net.Conn) { _ = c.Close() }(conn)
		}
	}()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+ln.Addr().String())
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")

	var stdout, stderr bytes.Buffer
	env := map[string]string{
		"TEMPO_TOKEN":  "token-value",
		"TEMPO_TENANT": "tenant-value",
	}
	reqJSON := claimJSONWithTrace(t, nil, time.Now().UTC().Add(time.Hour))

	start := time.Now()
	runErr := runWithOptions(
		context.Background(),
		nil,
		strings.NewReader(reqJSON),
		&stdout,
		&stderr,
		getenv(env),
		time.Now,
		stubFactory(fixtureSnapshot()),
		claimOptions{
			disableGlobalProviders: true,
			shutdownTimeout:        150 * time.Millisecond,
		},
	)
	elapsed := time.Since(start)
	if runErr != nil {
		t.Fatalf("runWithOptions(blackhole OTLP) error = %v", runErr)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("runWithOptions(blackhole OTLP) took %v, expected bounded shutdown", elapsed)
	}
	var result sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &result); err != nil {
		t.Fatalf("stdout unmarshal error = %v", err)
	}
	if result.State != sdk.ResultComplete || result.Telemetry == nil {
		t.Fatalf("result = (state=%q, telemetry=%v), want complete with telemetry", result.State, result.Telemetry)
	}
}
