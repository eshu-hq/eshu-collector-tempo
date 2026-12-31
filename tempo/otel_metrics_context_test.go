// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type ctxMarkerKey struct{}

type ctxCapturingMeter struct {
	metricnoop.Meter

	mu       sync.Mutex
	contexts map[string][]context.Context
}

func newCtxCapturingMeter() *ctxCapturingMeter {
	return &ctxCapturingMeter{
		contexts: make(map[string][]context.Context),
	}
}

func (m *ctxCapturingMeter) record(name string, ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.contexts[name] = append(m.contexts[name], ctx)
}

func (m *ctxCapturingMeter) Int64Counter(name string, _ ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return &ctxCapturingCounter{meter: m, name: name}, nil
}

func (m *ctxCapturingMeter) Float64Histogram(name string, _ ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return &ctxCapturingHistogram{meter: m, name: name}, nil
}

type ctxCapturingCounter struct {
	metricnoop.Int64Counter
	meter *ctxCapturingMeter
	name  string
}

func (c *ctxCapturingCounter) Add(ctx context.Context, _ int64, _ ...metric.AddOption) {
	c.meter.record(c.name, ctx)
}

type ctxCapturingHistogram struct {
	metricnoop.Float64Histogram
	meter *ctxCapturingMeter
	name  string
}

func (h *ctxCapturingHistogram) Record(ctx context.Context, _ float64, _ ...metric.RecordOption) {
	h.meter.record(h.name, ctx)
}

func TestOTelMetricsDirectCallsPropagateCallerContext(t *testing.T) {
	t.Parallel()

	meter := newCtxCapturingMeter()
	rec, err := NewOTelMetrics(meter)
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}

	callerCtx := context.WithValue(context.Background(), ctxMarkerKey{}, "direct-call-ctx")
	rec.RecordFetch(callerCtx, ProviderTempo, "success", 10*time.Millisecond)
	rec.RecordRateLimited(callerCtx, ProviderTempo, 1)
	rec.RecordFactsEmitted(callerCtx, ProviderTempo, map[string]int64{KindSourceInstance: 1})
	rec.RecordRedactions(callerCtx, ProviderTempo, 1)
	rec.RecordRetries(callerCtx, ProviderTempo, 1)
	rec.RecordStale(callerCtx, ProviderTempo, 1)
	rec.RecordHighCardinalityRejected(callerCtx, ProviderTempo, 1)

	for _, name := range []string{
		MetricProviderRequestsTotal,
		MetricFetchDurationSeconds,
		MetricRateLimitedTotal,
		MetricFactsEmittedTotal,
		MetricRedactionsTotal,
		MetricRetriesTotal,
		MetricStaleTotal,
		MetricHighCardinalityRejectedTotal,
	} {
		ctxs := meter.contexts[name]
		if len(ctxs) != 1 {
			t.Errorf("instrument %q recorded %d calls, want 1", name, len(ctxs))
			continue
		}
		if got := ctxs[0].Value(ctxMarkerKey{}); got != "direct-call-ctx" {
			t.Errorf("instrument %q ctx marker = %v, want %q", name, got, "direct-call-ctx")
		}
	}
}

func TestClaimedSourceCollectPropagatesCallerContextToOTelMetrics(t *testing.T) {
	t.Parallel()

	t.Run("success path", func(t *testing.T) {
		t.Parallel()

		meter := newCtxCapturingMeter()
		rec, err := NewOTelMetrics(meter)
		if err != nil {
			t.Fatalf("NewOTelMetrics() error = %v", err)
		}

		sr := tracetest.NewSpanRecorder()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
		defer func() { _ = tp.Shutdown(context.Background()) }()

		snap := stubSnapshot()
		snap.Stats.Redactions = 2
		snap.Stats.RateLimits = 1
		snap.Stats.Retries = 1
		snap.Stats.Stale = 1
		snap.Stats.HighCardinalityRejected = 3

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
				return &stubEvidenceClient{result: snap}, nil
			},
			Now:     func() time.Time { return parityObservedAt },
			Metrics: rec,
			Tracer:  tp.Tracer("tempo-test"),
		})
		if err != nil {
			t.Fatalf("NewClaimedSource() error = %v", err)
		}

		callerCtx := context.WithValue(context.Background(), ctxMarkerKey{}, "success-claim-ctx")
		if _, err := source.Collect(callerCtx, testClaim()); err != nil {
			t.Fatalf("Collect() error = %v", err)
		}

		ended := sr.Ended()
		if len(ended) == 0 {
			t.Fatal("expected ended spans")
		}
		wantTraceID := ended[0].SpanContext().TraceID()

		wantInstruments := []string{
			MetricProviderRequestsTotal,
			MetricFetchDurationSeconds,
			MetricFactsEmittedTotal,
			MetricRateLimitedTotal,
			MetricRetriesTotal,
			MetricRedactionsTotal,
			MetricHighCardinalityRejectedTotal,
			MetricStaleTotal,
		}
		for _, name := range wantInstruments {
			ctxs := meter.contexts[name]
			if len(ctxs) == 0 {
				t.Errorf("instrument %q recorded 0 calls, want >= 1", name)
				continue
			}
			for i, gotCtx := range ctxs {
				if got := gotCtx.Value(ctxMarkerKey{}); got != "success-claim-ctx" {
					t.Errorf("%s call %d ctx marker = %v, want %q", name, i, got, "success-claim-ctx")
				}
				if gotTraceID := trace.SpanFromContext(gotCtx).SpanContext().TraceID(); gotTraceID != wantTraceID {
					t.Errorf("%s call %d trace ID = %s, want %s", name, i, gotTraceID, wantTraceID)
				}
			}
		}
	})

	t.Run("failure path", func(t *testing.T) {
		t.Parallel()

		meter := newCtxCapturingMeter()
		rec, err := NewOTelMetrics(meter)
		if err != nil {
			t.Fatalf("NewOTelMetrics() error = %v", err)
		}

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
					result: CollectionResult{Stats: CollectionStats{Retries: 2}},
					err: ProviderHTTPError{
						Provider:   "tempo",
						StatusCode: http.StatusTooManyRequests,
						Operation:  "list_tags",
					},
				}, nil
			},
			Now:     func() time.Time { return parityObservedAt },
			Metrics: rec,
			Tracer:  tp.Tracer("tempo-test"),
		})
		if err != nil {
			t.Fatalf("NewClaimedSource() error = %v", err)
		}

		callerCtx := context.WithValue(context.Background(), ctxMarkerKey{}, "failure-claim-ctx")
		if _, err := source.Collect(callerCtx, testClaim()); err == nil {
			t.Fatal("Collect() error = nil, want provider failure")
		}

		ended := sr.Ended()
		if len(ended) == 0 {
			t.Fatal("expected ended spans")
		}
		wantTraceID := ended[0].SpanContext().TraceID()

		for _, name := range []string{
			MetricProviderRequestsTotal,
			MetricFetchDurationSeconds,
			MetricRateLimitedTotal,
			MetricRetriesTotal,
		} {
			ctxs := meter.contexts[name]
			if len(ctxs) == 0 {
				t.Errorf("instrument %q recorded 0 calls, want >= 1", name)
				continue
			}
			for i, gotCtx := range ctxs {
				if got := gotCtx.Value(ctxMarkerKey{}); got != "failure-claim-ctx" {
					t.Errorf("%s call %d ctx marker = %v, want %q", name, i, got, "failure-claim-ctx")
				}
				if gotTraceID := trace.SpanFromContext(gotCtx).SpanContext().TraceID(); gotTraceID != wantTraceID {
					t.Errorf("%s call %d trace ID = %s, want %s", name, i, gotTraceID, wantTraceID)
				}
			}
		}
	})
}
