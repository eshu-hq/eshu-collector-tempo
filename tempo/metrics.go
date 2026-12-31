// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"time"
)

// MetricsRecorder is the collector telemetry seam for eshu_dp_tempo_*
// counters and histograms. NewOTelMetrics binds every method to an
// OpenTelemetry Meter so metrics flow through collector.Result.Telemetry. A
// nil recorder disables recording; DiscardMetrics returns the no-op recorder.
type MetricsRecorder interface {
	// RecordFetch records one bounded provider request and its latency.
	RecordFetch(ctx context.Context, provider string, statusClass string, latency time.Duration)
	// RecordRateLimited records provider-throttled requests.
	RecordRateLimited(ctx context.Context, provider string, count int)
	// RecordFactsEmitted records emitted facts by kind.
	RecordFactsEmitted(ctx context.Context, provider string, counts map[string]int64)
	// RecordRedactions records metadata-only redactions applied.
	RecordRedactions(ctx context.Context, provider string, count int)
	// RecordRetries records provider request retries.
	RecordRetries(ctx context.Context, provider string, count int)
	// RecordStale records stale evidence observations.
	RecordStale(ctx context.Context, provider string, count int)
	// RecordHighCardinalityRejected records rejected high-cardinality
	// tag values.
	RecordHighCardinalityRejected(ctx context.Context, provider string, count int)
}

type discardMetrics struct{}

// DiscardMetrics returns the no-op MetricsRecorder.
func DiscardMetrics() MetricsRecorder {
	return discardMetrics{}
}

func (discardMetrics) RecordFetch(context.Context, string, string, time.Duration) {}

func (discardMetrics) RecordRateLimited(context.Context, string, int)               {}
func (discardMetrics) RecordFactsEmitted(context.Context, string, map[string]int64) {}
func (discardMetrics) RecordRedactions(context.Context, string, int)                {}
func (discardMetrics) RecordRetries(context.Context, string, int)                   {}
func (discardMetrics) RecordStale(context.Context, string, int)                     {}
func (discardMetrics) RecordHighCardinalityRejected(context.Context, string, int)   {}

func (s *ClaimedSource) metrics() MetricsRecorder {
	if s == nil || s.recorder == nil {
		return DiscardMetrics()
	}
	return s.recorder
}

func (s *ClaimedSource) recordFetch(ctx context.Context, target TargetConfig, statusClass string, startedAt time.Time) {
	elapsed := s.currentTime().Sub(startedAt)
	if elapsed < 0 {
		elapsed = 0
	}
	s.metrics().RecordFetch(ctx, ProviderTempo, statusClass, elapsed)
}

func (s *ClaimedSource) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *ClaimedSource) recordRateLimit(ctx context.Context, target TargetConfig, failure ProviderFailure) {
	if failure.FailureClass() != FailureRateLimited {
		return
	}
	s.recordRateLimits(ctx, target, 1)
}

func (s *ClaimedSource) recordRateLimits(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRateLimited(ctx, ProviderTempo, count)
}

func (s *ClaimedSource) recordFacts(ctx context.Context, target TargetConfig, facts []emittedFact) {
	if len(facts) == 0 {
		return
	}
	counts := map[string]int64{}
	for _, fact := range facts {
		counts[fact.Kind]++
	}
	s.metrics().RecordFactsEmitted(ctx, ProviderTempo, counts)
}

func (s *ClaimedSource) recordRedactions(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRedactions(ctx, ProviderTempo, count)
}

func (s *ClaimedSource) recordRetries(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRetries(ctx, ProviderTempo, count)
}

func (s *ClaimedSource) recordStale(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordStale(ctx, ProviderTempo, count)
}

func (s *ClaimedSource) recordHighCardinality(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordHighCardinalityRejected(ctx, ProviderTempo, count)
}
