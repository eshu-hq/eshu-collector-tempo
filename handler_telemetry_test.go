// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/eshu-hq/eshu-collector-tempo/tempo"
)

func TestHandleEmitsCanonicalStderrLogsOnSuccessAndFailure(t *testing.T) {
	t.Parallel()

	const (
		secretToken  = "CANARY-TEMPO-TOKEN-9911"
		secretTenant = "CANARY-TEMPO-TENANT-9911"
	)

	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() {
		_ = tp.Shutdown(context.Background())
		_ = mp.Shutdown(context.Background())
	}()

	var successBuf bytes.Buffer
	env := map[string]string{
		"TEMPO_TOKEN":  secretToken,
		"TEMPO_TENANT": secretTenant,
	}
	cfg := testConfig(t)
	cfg["targets"].([]any)[0].(map[string]any)["tenant_id_env"] = "TEMPO_TENANT"

	ctx, parentSpan := tp.Tracer("test").Start(context.Background(), "parent")
	handler := Handler{
		Getenv: func(k string) string { return env[k] },
		Now:    func() time.Time { return time.Now().UTC() },
		ClientFactory: func(tempo.TargetConfig) (tempo.EvidenceClient, error) {
			return stubTempoClient{snapshot: fixtureSnapshot()}, nil
		},
		Meter:  mp.Meter("tempo-handler-test"),
		Tracer: tp.Tracer("tempo-handler-test"),
		Log:    &successBuf,
	}

	res := handler.Handle(ctx, Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          cfg,
	})
	parentSpan.End()

	if res.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete", res.State)
	}
	if successBuf.Len() == 0 {
		t.Fatal("success claim wrote no canonical log record")
	}
	for _, secret := range []string{secretToken, secretTenant, "tempo.example.test"} {
		if strings.Contains(successBuf.String(), secret) {
			t.Fatalf("success log leaked %q: %s", secret, successBuf.String())
		}
	}

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(successBuf.Bytes()), &rec); err != nil {
		t.Fatalf("success log is not valid JSON: %v\n%s", err, successBuf.String())
	}
	if rec["service_name"] != ServiceName {
		t.Errorf("service_name = %v, want %q", rec["service_name"], ServiceName)
	}
	if rec["service_namespace"] != telemetrycontract.DefaultServiceNamespace {
		t.Errorf("service_namespace = %v, want %q", rec["service_namespace"], telemetrycontract.DefaultServiceNamespace)
	}
	if rec["event_name"] != "collector.claim_completed" {
		t.Errorf("event_name = %v, want collector.claim_completed", rec["event_name"])
	}
	if rec["pipeline_phase"] != telemetrycontract.PhaseEmission {
		t.Errorf("pipeline_phase = %v, want %q", rec["pipeline_phase"], telemetrycontract.PhaseEmission)
	}
	if rec["severity_text"] != "INFO" {
		t.Errorf("severity_text = %v, want INFO", rec["severity_text"])
	}
	if rec["state"] != string(sdk.ResultComplete) {
		t.Errorf("state = %v, want complete", rec["state"])
	}
	if rec["trace_id"] != parentSpan.SpanContext().TraceID().String() {
		t.Errorf("trace_id = %v, want %s", rec["trace_id"], parentSpan.SpanContext().TraceID().String())
	}
	if _, hasFailure := rec["failure_class"]; hasFailure {
		t.Errorf("success log unexpectedly carried failure_class: %v", rec["failure_class"])
	}

	// Verify live OTEL metrics were recorded through Handler.Meter.
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("ManualReader.Collect() error = %v", err)
	}
	tel, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil || tel == nil || len(tel.Counters) == 0 || len(tel.Histograms) == 0 {
		t.Fatalf("ConvertResourceMetrics() = (%+v, %v), want live counters and histograms", tel, err)
	}

	// Verify failure path emits canonical WARN JSON with failure_class and operation.
	var failBuf bytes.Buffer
	b, err := telemetrycontract.NewBootstrap(ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	failHandler := Handler{
		Getenv: func(k string) string { return env[k] },
		Now:    func() time.Time { return time.Now().UTC() },
		ClientFactory: func(tempo.TargetConfig) (tempo.EvidenceClient, error) {
			return stubTempoClient{
				err: tempo.ProviderHTTPError{
					Provider:   "tempo",
					StatusCode: http.StatusTooManyRequests,
					Operation:  "list_tags",
					Message:    secretToken,
				},
			}, nil
		},
		Logger: telemetrycontract.NewLoggerWithWriter(b, "collector", "collector", &failBuf),
	}
	failRes := failHandler.Handle(context.Background(), Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          cfg,
	})
	if failRes.State != sdk.ResultRetryable {
		t.Fatalf("failure State = %q, want retryable", failRes.State)
	}
	if strings.Contains(failBuf.String(), secretToken) {
		t.Fatalf("failure log leaked secret: %s", failBuf.String())
	}
	var failRec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(failBuf.Bytes()), &failRec); err != nil {
		t.Fatalf("failure log is not valid JSON: %v\n%s", err, failBuf.String())
	}
	if failRec["severity_text"] != "WARN" {
		t.Errorf("failure severity_text = %v, want WARN", failRec["severity_text"])
	}
	if failRec["failure_class"] != tempo.FailureRateLimited {
		t.Errorf("failure_class = %v, want %q", failRec["failure_class"], tempo.FailureRateLimited)
	}
	if failRec["operation"] != "list_tags" {
		t.Errorf("operation = %v, want list_tags", failRec["operation"])
	}
}

func TestLogClaimHandlesNilLoggerAndNegativeDuration(t *testing.T) {
	t.Parallel()

	LogClaim(context.Background(), nil, testClaim(), sdk.Result{}, -time.Second, "", "")

	var buf bytes.Buffer
	b, err := telemetrycontract.NewBootstrap(ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	logger := telemetrycontract.NewLoggerWithWriter(b, "collector", "collector", &buf)
	LogClaim(context.Background(), logger, testClaim(), sdk.Result{
		State: sdk.ResultPartial,
		Statuses: []sdk.Status{{
			Class:        sdk.StatusWarning,
			Partial:      true,
			WarningCount: 3,
		}},
	}, -time.Second, "", "")

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal log: %v", err)
	}
	if rec["duration_ms"] != float64(0) {
		t.Errorf("duration_ms = %v, want 0 for negative duration", rec["duration_ms"])
	}
	if rec["warning_count"] != float64(3) {
		t.Errorf("warning_count = %v, want 3", rec["warning_count"])
	}
}

type failingMeter struct {
	noop.Meter
}

func (failingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("synthetic meter counter init error")
}

func TestHandleLogsWarningWhenOTelMetricsInitFails(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	handler := Handler{
		Getenv: func(k string) string {
			if k == "TEMPO_TOKEN" {
				return "token-value"
			}
			return ""
		},
		Now: func() time.Time { return time.Now().UTC() },
		ClientFactory: func(tempo.TargetConfig) (tempo.EvidenceClient, error) {
			return stubTempoClient{snapshot: fixtureSnapshot()}, nil
		},
		Meter: failingMeter{},
		Log:   &logBuf,
	}

	res := handler.Handle(context.Background(), Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          testConfig(t),
	})
	if res.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete even when metrics init fails", res.State)
	}

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines = %d, want 2 (metrics_init_failed + claim_completed):\n%s", len(lines), logBuf.String())
	}
	var initRec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &initRec); err != nil {
		t.Fatalf("unmarshal init warning: %v", err)
	}
	if initRec["event_name"] != "collector.metrics_init_failed" {
		t.Errorf("event_name = %v, want collector.metrics_init_failed", initRec["event_name"])
	}
	if initRec["severity_text"] != "WARN" {
		t.Errorf("severity_text = %v, want WARN", initRec["severity_text"])
	}
}

func TestEffectiveMaxResultBytes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		config map[string]any
		want   int
	}{
		{"nil config", nil, DefaultMaxResultBytes},
		{"no limits", map[string]any{"targets": []any{}}, DefaultMaxResultBytes},
		{"zero limit", map[string]any{"limits": map[string]any{"maxResultBytes": float64(0)}}, DefaultMaxResultBytes},
		{"custom limit", map[string]any{"limits": map[string]any{"maxResultBytes": float64(4096)}}, 4096},
		{"negative limit", map[string]any{"limits": map[string]any{"maxResultBytes": float64(-1)}}, DefaultMaxResultBytes},
		{"over ceiling", map[string]any{"limits": map[string]any{"maxResultBytes": float64(maxResultBytesCeiling + 1)}}, DefaultMaxResultBytes},
		{"wrong type", map[string]any{"limits": "bad"}, DefaultMaxResultBytes},
		{"unmarshalable", map[string]any{"bad": make(chan int)}, DefaultMaxResultBytes},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := EffectiveMaxResultBytes(tc.config); got != tc.want {
				t.Fatalf("EffectiveMaxResultBytes() = %d, want %d", got, tc.want)
			}
		})
	}
}
