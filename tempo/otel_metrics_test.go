// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract/observability"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewOTelMetricsNilMeterReturnsDiscard(t *testing.T) {
	t.Parallel()

	rec, err := NewOTelMetrics(nil)
	if err != nil {
		t.Fatalf("NewOTelMetrics(nil) error = %v", err)
	}
	if rec == nil {
		t.Fatal("NewOTelMetrics(nil) returned nil recorder")
	}
	ctx := context.Background()
	rec.RecordFetch(ctx, ProviderTempo, "success", time.Millisecond)
	rec.RecordRateLimited(ctx, ProviderTempo, 1)
	rec.RecordFactsEmitted(ctx, ProviderTempo, map[string]int64{KindSourceInstance: 1})
	rec.RecordRedactions(ctx, ProviderTempo, 1)
	rec.RecordRetries(ctx, ProviderTempo, 1)
	rec.RecordStale(ctx, ProviderTempo, 1)
	rec.RecordHighCardinalityRejected(ctx, ProviderTempo, 1)
}

func TestNewOTelMetricsRecordsAllTempoSeriesAndValidates(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() { _ = mp.Shutdown(context.Background()) }()

	rec, err := NewOTelMetrics(mp.Meter("tempo-test"))
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}

	ctx := context.Background()
	rec.RecordFetch(ctx, "", "", -5*time.Millisecond)
	rec.RecordFetch(ctx, ProviderTempo, "success", 250*time.Millisecond)
	rec.RecordRateLimited(ctx, ProviderTempo, 0)
	rec.RecordRateLimited(ctx, ProviderTempo, 2)
	rec.RecordFactsEmitted(ctx, ProviderTempo, nil)
	rec.RecordFactsEmitted(ctx, ProviderTempo, map[string]int64{
		"":                      5,
		KindSourceInstance:      0,
		KindObservedTraceSignal: 3,
		KindServiceGraphEdge:    2,
		KindCoverageWarning:     1,
	})
	rec.RecordRedactions(ctx, ProviderTempo, -1)
	rec.RecordRedactions(ctx, ProviderTempo, 4)
	rec.RecordRetries(ctx, ProviderTempo, 0)
	rec.RecordRetries(ctx, ProviderTempo, 3)
	rec.RecordStale(ctx, ProviderTempo, 0)
	rec.RecordStale(ctx, ProviderTempo, 1)
	rec.RecordHighCardinalityRejected(ctx, ProviderTempo, 0)
	rec.RecordHighCardinalityRejected(ctx, ProviderTempo, 5)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("ManualReader.Collect() error = %v", err)
	}
	tel, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil {
		t.Fatalf("ConvertResourceMetrics() error = %v", err)
	}
	if tel == nil {
		t.Fatal("ConvertResourceMetrics() = nil, want non-nil telemetry")
	}
	if err := tel.Validate(); err != nil {
		t.Fatalf("Telemetry.Validate() error = %v", err)
	}

	counters := map[string]float64{}
	for _, c := range tel.Counters {
		if !strings.HasPrefix(c.Name, MetricPrefix) {
			t.Errorf("counter %q does not start with %q", c.Name, MetricPrefix)
		}
		key := c.Name
		if sc := c.Labels[attrStatusClass]; sc != "" {
			key += ":" + sc
		}
		if fk := c.Labels[attrFactKind]; fk != "" {
			key += ":" + fk
		}
		counters[key] = c.Value
	}

	wantCounters := map[string]float64{
		MetricProviderRequestsTotal + ":unknown":                1,
		MetricProviderRequestsTotal + ":success":                1,
		MetricRateLimitedTotal:                                  2,
		MetricFactsEmittedTotal + ":" + KindObservedTraceSignal: 3,
		MetricFactsEmittedTotal + ":" + KindServiceGraphEdge:    2,
		MetricFactsEmittedTotal + ":" + KindCoverageWarning:     1,
		MetricRedactionsTotal:                                   4,
		MetricRetriesTotal:                                      3,
		MetricStaleTotal:                                        1,
		MetricHighCardinalityRejectedTotal:                      5,
	}
	for key, want := range wantCounters {
		if got := counters[key]; got != want {
			t.Errorf("counter %q = %v, want %v (all: %v)", key, got, want, counters)
		}
	}

	if len(tel.Histograms) != 2 {
		t.Fatalf("len(Histograms) = %d, want 2: %+v", len(tel.Histograms), tel.Histograms)
	}
	for _, h := range tel.Histograms {
		if h.Name != MetricFetchDurationSeconds {
			t.Errorf("histogram Name = %q, want %q", h.Name, MetricFetchDurationSeconds)
		}
		if h.Unit != "s" {
			t.Errorf("histogram Unit = %q, want s", h.Unit)
		}
		if !slices.Equal(h.Bounds, fetchDurationBuckets) {
			t.Errorf("histogram Bounds = %v, want %v", h.Bounds, fetchDurationBuckets)
		}
	}
}

func TestClaimedSourceEmitsLiveMetricsAndSpans(t *testing.T) {
	t.Parallel()

	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	rec, err := NewOTelMetrics(mp.Meter("tempo-test"))
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}

	snap := stubSnapshot()
	snap.Stats.Retries = 1
	snap.Stats.RateLimits = 1
	snap.Stats.Stale = 1
	snap.Stats.HighCardinalityRejected = 2
	snap.Stats.Partial = true
	snap.Stats.Truncated = true

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
		Targets: []TargetConfig{{
			ScopeID:       "tempo:parity:prod",
			InstanceID:    "tempo-parity",
			BaseURL:       "https://tempo.example.test",
			Token:         "secret-tempo-token",
			TenantID:      "secret-tempo-tenant",
			ResourceLimit: 50,
			Enabled:       true,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) {
			return &stubEvidenceClient{result: snap}, nil
		},
		Now:     func() time.Time { return parityObservedAt },
		Metrics: rec,
		Tracer:  tp.Tracer("tempo-test"),
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}

	if _, err := source.Collect(context.Background(), testClaim()); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect() metrics error = %v", err)
	}
	tel, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil || tel == nil {
		t.Fatalf("ConvertResourceMetrics() = (%+v, %v), want non-nil telemetry", tel, err)
	}

	_ = tp.Shutdown(context.Background())
	_ = mp.Shutdown(context.Background())

	ended := sr.Ended()
	if len(ended) != 2 {
		t.Fatalf("ended spans = %d, want 2 (tempo.fetch + tempo.observe)", len(ended))
	}
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, span := range ended {
		byName[span.Name()] = span
		for _, attr := range span.Attributes() {
			val := attr.Value.String()
			for _, forbidden := range []string{"secret-tempo-token", "secret-tempo-tenant", "tempo.example.test"} {
				if strings.Contains(val, forbidden) {
					t.Errorf("span %q attr %q leaked %q", span.Name(), attr.Key, forbidden)
				}
			}
		}
	}
	observe, ok := byName[observability.SpanTempoObserve]
	if !ok {
		t.Fatalf("missing %q span", observability.SpanTempoObserve)
	}
	fetch, ok := byName[observability.SpanTempoFetch]
	if !ok {
		t.Fatalf("missing %q span", observability.SpanTempoFetch)
	}
	if fetch.Parent().SpanID() != observe.SpanContext().SpanID() {
		t.Fatalf("tempo.fetch parent = %s, want tempo.observe %s", fetch.Parent().SpanID(), observe.SpanContext().SpanID())
	}
	if observe.Status().Code != codes.Ok || fetch.Status().Code != codes.Ok {
		t.Fatalf("span status codes = (%v, %v), want Ok", observe.Status().Code, fetch.Status().Code)
	}
}

func TestClaimedSourceRecordsErrorSpansOnFailure(t *testing.T) {
	t.Parallel()

	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
		Targets: []TargetConfig{{
			ScopeID:       "tempo:parity:prod",
			InstanceID:    "tempo-parity",
			BaseURL:       "https://tempo.example.test",
			ResourceLimit: 50,
			Enabled:       true,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) {
			return &stubEvidenceClient{
				err: ProviderHTTPError{
					Provider:   "tempo",
					StatusCode: http.StatusTooManyRequests,
					Operation:  "list_tags",
					Message:    "secret-provider-body",
				},
			}, nil
		},
		Now:    func() time.Time { return parityObservedAt },
		Tracer: tp.Tracer("tempo-test"),
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}

	if _, err := source.Collect(context.Background(), testClaim()); err == nil {
		t.Fatal("Collect() error = nil, want provider failure")
	}

	ended := sr.Ended()
	if len(ended) != 2 {
		t.Fatalf("ended spans = %d, want 2", len(ended))
	}
	for _, span := range ended {
		if span.Status().Code != codes.Error {
			t.Errorf("span %q status = %v, want Error", span.Name(), span.Status().Code)
		}
		if strings.Contains(span.Status().Description, "secret-provider-body") {
			t.Errorf("span %q status leaked raw provider message", span.Name())
		}
		if span.Status().Description != FailureRateLimited {
			t.Errorf("span %q status description = %q, want %q", span.Name(), span.Status().Description, FailureRateLimited)
		}
	}
}

func TestOTelMetricsEnforcesClosedSetLabelAllowlists(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() { _ = mp.Shutdown(context.Background()) }()

	rec, err := NewOTelMetrics(mp.Meter("tempo-hostile-test"))
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}

	hostileValues := []string{
		"https://tempo.internal/secret",
		"Bearer CANARY-METRIC-TOKEN",
		"tenant-canary-99",
		"arbitrary_status_class",
		"observability.foreign_fact_kind",
		"secret_fact_kind",
	}

	ctx := context.Background()
	// Hostile providers and status classes must collapse to "unknown".
	rec.RecordFetch(ctx, "https://tempo.internal/secret", "arbitrary_status_class", 10*time.Millisecond)
	rec.RecordFetch(ctx, "Bearer CANARY-METRIC-TOKEN", "http 500 body=secret", 20*time.Millisecond)
	rec.RecordFetch(ctx, "", "", 5*time.Millisecond)

	// Every valid closed-set status class must pass through unchanged.
	for _, sc := range []string{
		"success",
		FailureRetryable,
		FailureRateLimited,
		FailureAuthDenied,
		FailureTerminal,
	} {
		rec.RecordFetch(ctx, ProviderTempo, sc, 15*time.Millisecond)
	}

	rec.RecordRateLimited(ctx, "tenant-canary-99", 2)
	rec.RecordRedactions(ctx, "https://tempo.internal/secret", 3)
	rec.RecordRetries(ctx, "Bearer CANARY-METRIC-TOKEN", 1)
	rec.RecordStale(ctx, "tenant-canary-99", 1)
	rec.RecordHighCardinalityRejected(ctx, "https://tempo.internal/secret", 4)

	// Unknown fact kinds must be skipped completely; all 4 manifest kinds pass.
	rec.RecordFactsEmitted(ctx, "tenant-canary-99", map[string]int64{
		KindSourceInstance:                1,
		KindObservedTraceSignal:           2,
		KindCoverageWarning:               3,
		KindServiceGraphEdge:              4,
		"observability.foreign_fact_kind": 99,
		"secret_fact_kind":                42,
		"":                                7,
	})

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("ManualReader.Collect() error = %v", err)
	}
	tel, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil {
		t.Fatalf("ConvertResourceMetrics() error = %v", err)
	}
	if tel == nil {
		t.Fatal("ConvertResourceMetrics() = nil, want telemetry")
	}
	if err := tel.Validate(); err != nil {
		t.Fatalf("Telemetry.Validate() error = %v", err)
	}

	allowedProviders := map[string]bool{ProviderTempo: true, "unknown": true}
	allowedStatus := map[string]bool{
		"success":          true,
		FailureRetryable:   true,
		FailureRateLimited: true,
		FailureAuthDenied:  true,
		FailureTerminal:    true,
		"unknown":          true,
	}
	allowedFactKinds := map[string]bool{
		KindSourceInstance:      true,
		KindObservedTraceSignal: true,
		KindCoverageWarning:     true,
		KindServiceGraphEdge:    true,
	}

	seenStatus := map[string]bool{}
	seenFactKinds := map[string]float64{}
	checkLabels := func(metricName string, labels map[string]string) {
		for k, v := range labels {
			for _, hostile := range hostileValues {
				if strings.Contains(v, hostile) {
					t.Errorf("%s label %q leaked hostile value %q: %q", metricName, k, hostile, v)
				}
			}
		}
		if p, ok := labels[attrProvider]; ok && !allowedProviders[p] {
			t.Errorf("%s provider label = %q, outside closed set", metricName, p)
		}
		if sc, ok := labels[attrStatusClass]; ok {
			if !allowedStatus[sc] {
				t.Errorf("%s status_class label = %q, outside closed set", metricName, sc)
			}
			seenStatus[sc] = true
		}
		if fk, ok := labels[attrFactKind]; ok && !allowedFactKinds[fk] {
			t.Errorf("%s fact_kind label = %q, outside manifest allowlist", metricName, fk)
		}
	}

	for _, c := range tel.Counters {
		checkLabels(c.Name, c.Labels)
		if c.Name == MetricFactsEmittedTotal {
			seenFactKinds[c.Labels[attrFactKind]] += c.Value
		}
		if c.Name == MetricProviderRequestsTotal && c.Labels[attrProvider] == "unknown" && c.Labels[attrStatusClass] == "unknown" {
			if c.Value != 3 {
				t.Errorf("unknown provider/status_class counter = %v, want 3", c.Value)
			}
		}
	}
	for _, h := range tel.Histograms {
		checkLabels(h.Name, h.Labels)
	}

	for sc := range allowedStatus {
		if !seenStatus[sc] {
			t.Errorf("missing expected status_class %q in recorded series", sc)
		}
	}
	wantFacts := map[string]float64{
		KindSourceInstance:      1,
		KindObservedTraceSignal: 2,
		KindCoverageWarning:     3,
		KindServiceGraphEdge:    4,
	}
	if len(seenFactKinds) != len(wantFacts) {
		t.Fatalf("recorded fact kinds = %v, want %v", seenFactKinds, wantFacts)
	}
	for kind, want := range wantFacts {
		if got := seenFactKinds[kind]; got != want {
			t.Errorf("fact_kind %q count = %v, want %v", kind, got, want)
		}
	}
}
