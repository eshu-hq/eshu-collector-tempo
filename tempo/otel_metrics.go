// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// MetricPrefix and the instrument names below match manifest.yaml
// spec.telemetry.metricsPrefix and Eshu's eshu_dp_tempo_* metric vocabulary.
const (
	// MetricPrefix is the component-owned Prometheus/OpenTelemetry metric prefix.
	MetricPrefix = "eshu_dp_tempo_"

	// MetricProviderRequestsTotal counts bounded Tempo provider metadata
	// requests by provider and status class.
	MetricProviderRequestsTotal = MetricPrefix + "provider_requests_total"
	// MetricFetchDurationSeconds observes bounded Tempo metadata fetch duration
	// in seconds by provider and status class.
	MetricFetchDurationSeconds = MetricPrefix + "fetch_duration_seconds"
	// MetricFactsEmittedTotal counts emitted Tempo observability facts by kind.
	MetricFactsEmittedTotal = MetricPrefix + "facts_emitted_total"
	// MetricRateLimitedTotal counts Tempo provider rate-limited responses.
	MetricRateLimitedTotal = MetricPrefix + "rate_limited_total"
	// MetricRetriesTotal counts Tempo provider HTTP request retries.
	MetricRetriesTotal = MetricPrefix + "retries_total"
	// MetricRedactionsTotal counts metadata-only Tempo redactions applied.
	MetricRedactionsTotal = MetricPrefix + "redactions_total"
	// MetricHighCardinalityRejectedTotal counts rejected high-cardinality
	// Tempo tag-value reads.
	MetricHighCardinalityRejectedTotal = MetricPrefix + "high_cardinality_rejected_total"
	// MetricStaleTotal counts Tempo metadata observations classified stale.
	MetricStaleTotal = MetricPrefix + "stale_total"
)

const (
	attrProvider    = telemetrycontract.MetricDimensionProvider
	attrStatusClass = telemetrycontract.MetricDimensionStatusClass
	attrFactKind    = telemetrycontract.MetricDimensionFactKind
)

// fetchDurationBuckets matches Eshu's canonical Tempo fetch latency histogram
// boundaries in seconds (0.01s to 60s).
var fetchDurationBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

type otelMetrics struct {
	providerRequests metric.Int64Counter
	fetchDuration    metric.Float64Histogram
	factsEmitted     metric.Int64Counter
	rateLimited      metric.Int64Counter
	retries          metric.Int64Counter
	redactions       metric.Int64Counter
	highCardRejected metric.Int64Counter
	stale            metric.Int64Counter
}

// NewOTelMetrics builds a MetricsRecorder backed by an OpenTelemetry Meter so
// eshu_dp_tempo_* counters and histograms are recorded onto the collector's
// MeterProvider and exported in collector.Result.Telemetry. A nil meter
// returns DiscardMetrics.
func NewOTelMetrics(meter metric.Meter) (MetricsRecorder, error) {
	if meter == nil {
		return DiscardMetrics(), nil
	}
	providerRequests, err := meter.Int64Counter(
		MetricProviderRequestsTotal,
		metric.WithDescription("Total Tempo provider metadata requests by provider and status class."),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricProviderRequestsTotal, err)
	}
	fetchDuration, err := meter.Float64Histogram(
		MetricFetchDurationSeconds,
		metric.WithDescription("Tempo metadata fetch duration by provider and status class."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(fetchDurationBuckets...),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s histogram: %w", MetricFetchDurationSeconds, err)
	}
	factsEmitted, err := meter.Int64Counter(
		MetricFactsEmittedTotal,
		metric.WithDescription("Total Tempo observability source facts emitted by provider and fact kind."),
		metric.WithUnit("{fact}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricFactsEmittedTotal, err)
	}
	rateLimited, err := meter.Int64Counter(
		MetricRateLimitedTotal,
		metric.WithDescription("Total Tempo provider metadata requests that ended rate limited by provider."),
		metric.WithUnit("{event}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricRateLimitedTotal, err)
	}
	retries, err := meter.Int64Counter(
		MetricRetriesTotal,
		metric.WithDescription("Total Tempo provider metadata request retries by provider."),
		metric.WithUnit("{retry}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricRetriesTotal, err)
	}
	redactions, err := meter.Int64Counter(
		MetricRedactionsTotal,
		metric.WithDescription("Total Tempo metadata redactions by provider."),
		metric.WithUnit("{redaction}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricRedactionsTotal, err)
	}
	highCardRejected, err := meter.Int64Counter(
		MetricHighCardinalityRejectedTotal,
		metric.WithDescription("Total Tempo high-cardinality tag-value reads rejected by provider."),
		metric.WithUnit("{tag}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricHighCardinalityRejectedTotal, err)
	}
	stale, err := meter.Int64Counter(
		MetricStaleTotal,
		metric.WithDescription("Total Tempo metadata observations classified stale by provider."),
		metric.WithUnit("{observation}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricStaleTotal, err)
	}
	return &otelMetrics{
		providerRequests: providerRequests,
		fetchDuration:    fetchDuration,
		factsEmitted:     factsEmitted,
		rateLimited:      rateLimited,
		retries:          retries,
		redactions:       redactions,
		highCardRejected: highCardRejected,
		stale:            stale,
	}, nil
}

func boundedProvider(provider string) string {
	switch strings.TrimSpace(provider) {
	case ProviderTempo:
		return ProviderTempo
	default:
		return "unknown"
	}
}

func boundedStatusClass(statusClass string) string {
	switch strings.TrimSpace(statusClass) {
	case "success":
		return "success"
	case FailureRetryable:
		return FailureRetryable
	case FailureRateLimited:
		return FailureRateLimited
	case FailureAuthDenied:
		return FailureAuthDenied
	case FailureTerminal:
		return FailureTerminal
	default:
		return "unknown"
	}
}

func boundedFactKind(kind string) (string, bool) {
	switch strings.TrimSpace(kind) {
	case KindSourceInstance:
		return KindSourceInstance, true
	case KindObservedTraceSignal:
		return KindObservedTraceSignal, true
	case KindCoverageWarning:
		return KindCoverageWarning, true
	case KindServiceGraphEdge:
		return KindServiceGraphEdge, true
	default:
		return "", false
	}
}

func (m *otelMetrics) RecordFetch(ctx context.Context, provider string, statusClass string, latency time.Duration) {
	if latency < 0 {
		latency = 0
	}
	attrs := metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
		attribute.String(attrStatusClass, boundedStatusClass(statusClass)),
	)
	m.providerRequests.Add(ctx, 1, attrs)
	m.fetchDuration.Record(ctx, latency.Seconds(), attrs)
}

func (m *otelMetrics) RecordRateLimited(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.rateLimited.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordFactsEmitted(ctx context.Context, provider string, counts map[string]int64) {
	if len(counts) == 0 {
		return
	}
	prov := boundedProvider(provider)
	for kind, count := range counts {
		allowedKind, ok := boundedFactKind(kind)
		if !ok || count <= 0 {
			continue
		}
		m.factsEmitted.Add(ctx, count, metric.WithAttributes(
			attribute.String(attrProvider, prov),
			attribute.String(attrFactKind, allowedKind),
		))
	}
}

func (m *otelMetrics) RecordRedactions(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.redactions.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordRetries(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.retries.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordStale(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.stale.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordHighCardinalityRejected(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.highCardRejected.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}
