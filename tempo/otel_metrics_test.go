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
	rec.RecordFetch(ProviderTempo, "success", time.Millisecond)
	rec.RecordRateLimited(ProviderTempo, 1)
	rec.RecordFactsEmitted(ProviderTempo, map[string]int64{KindSourceInstance: 1})
	rec.RecordRedactions(ProviderTempo, 1)
	rec.RecordRetries(ProviderTempo, 1)
	rec.RecordStale(ProviderTempo, 1)
	rec.RecordHighCardinalityRejected(ProviderTempo, 1)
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

	rec.RecordFetch("", "", -5*time.Millisecond)
	rec.RecordFetch(ProviderTempo, "success", 250*time.Millisecond)
	rec.RecordRateLimited(ProviderTempo, 0)
	rec.RecordRateLimited(ProviderTempo, 2)
	rec.RecordFactsEmitted(ProviderTempo, nil)
	rec.RecordFactsEmitted(ProviderTempo, map[string]int64{
		"":                      5,
		KindSourceInstance:      0,
		KindObservedTraceSignal: 3,
		KindServiceGraphEdge:    2,
		KindCoverageWarning:     1,
	})
	rec.RecordRedactions(ProviderTempo, -1)
	rec.RecordRedactions(ProviderTempo, 4)
	rec.RecordRetries(ProviderTempo, 0)
	rec.RecordRetries(ProviderTempo, 3)
	rec.RecordStale(ProviderTempo, 0)
	rec.RecordStale(ProviderTempo, 1)
	rec.RecordHighCardinalityRejected(ProviderTempo, 0)
	rec.RecordHighCardinalityRejected(ProviderTempo, 5)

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
