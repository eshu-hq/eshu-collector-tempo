// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func TestBug1CollectEchoEmitsFreshnessProbeSignal(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/echo":
			_, _ = w.Write([]byte("echo"))
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{"name": "resource", "tags": []string{"service.name"}},
				},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "checkout"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:              "tempo-prod",
		InstanceID:           "tempo-main",
		BaseURL:              server.URL,
		FreshnessProbeEnable: true,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	var found bool
	for _, sig := range result.Signals {
		if sig.SignalKind == SignalKindFreshnessProbe {
			found = true
			if !strings.HasPrefix(sig.ProviderObjectID, "sha256:") {
				t.Fatalf("freshness_probe ProviderObjectID = %q, want sha256: prefix", sig.ProviderObjectID)
			}
			if sig.FreshnessState != FreshnessCurrent {
				t.Errorf("freshness_probe FreshnessState = %q, want %q", sig.FreshnessState, FreshnessCurrent)
			}
		}
	}
	if !found {
		t.Fatalf("expected %q signal from /api/echo, got signals: %#v", SignalKindFreshnessProbe, result.Signals)
	}
}

func TestBug2StaleAfterEvaluatedInClaimedSourceAndHTTPClient(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	staleSnapshot := stubSnapshot()
	staleSnapshot.ObservedAt = now.Add(-2 * time.Hour)
	recorder := &recordingMetrics{}

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
		Targets: []TargetConfig{{
			ScopeID:    "tempo:parity:prod",
			InstanceID: "tempo-parity",
			BaseURL:    "https://tempo.example.test",
			StaleAfter: 30 * time.Minute,
			Enabled:    true,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) {
			return &stubEvidenceClient{result: staleSnapshot}, nil
		},
		Now:     func() time.Time { return now },
		Metrics: recorder,
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}
	res, err := source.Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if res.State != collector.ResultPartial {
		t.Fatalf("State = %q, want partial when stale", res.State)
	}
	if recorder.stale == 0 {
		t.Fatal("RecordStale() was not called for stale observation")
	}
	var sawStaleWarning, sawStaleSource bool
	for _, f := range res.Facts {
		if f.Kind == KindSourceInstance && f.Payload["freshness_state"] == FreshnessStale {
			sawStaleSource = true
		}
		if f.Kind == KindCoverageWarning && f.Payload["warning_kind"] == WarningStale {
			sawStaleWarning = true
		}
		if f.Kind == KindObservedTraceSignal && f.Payload["freshness_state"] != FreshnessStale {
			t.Errorf("signal freshness_state = %v, want %q", f.Payload["freshness_state"], FreshnessStale)
		}
	}
	if !sawStaleSource || !sawStaleWarning {
		t.Fatalf("sawStaleSource=%v sawStaleWarning=%v, want both true", sawStaleSource, sawStaleWarning)
	}

	// Empty tags with StaleAfter > 0 also marks stale on HTTPClient path.
	emptyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"scopes": []map[string]any{}})
	}))
	defer emptyServer.Close()

	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: emptyServer.URL,
		Client:  emptyServer.Client(),
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	emptyRes, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:    "tempo-prod",
		InstanceID: "tempo-main",
		BaseURL:    emptyServer.URL,
		StaleAfter: 30 * time.Minute,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata(empty) error = %v", err)
	}
	if emptyRes.Stats.Stale == 0 || !emptyRes.Stats.Partial || !hasWarningReason(emptyRes.Warnings, WarningStale) {
		t.Fatalf("emptyRes stats=%+v warnings=%#v, want stale warning and Partial=true", emptyRes.Stats, emptyRes.Warnings)
	}

	if _, err := validateTarget(TargetConfig{
		ScopeID:    "tempo:prod",
		InstanceID: "tempo-main",
		BaseURL:    "https://tempo.example.test",
		StaleAfter: -time.Second,
		Enabled:    true,
	}); err == nil {
		t.Fatal("validateTarget(negative stale_after) = nil, want error")
	}
}

func TestBug3TruncationDetectedForTagsAndDuplicateFilledTagValues(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{"name": "span", "tags": []string{"http.method", "http.route"}},
					{"name": "resource", "tags": []string{"service.name", "deployment.environment"}},
				},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			// 3 raw entries with limit=2 deduping to 2 unique values:
			// page was still truncated at limit+1 even though unique count <= 2.
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{
					{"type": "string", "value": "checkout"},
					{"type": "string", "value": "billing"},
					{"type": "string", "value": "checkout"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:            "tempo-prod",
		InstanceID:         "tempo-main",
		BaseURL:            server.URL,
		ResourceLimit:      2,
		TagValueNames:      []string{"resource.service.name"},
		MaxTagValuesPerTag: 2,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if !result.Stats.Truncated || !result.Stats.Partial {
		t.Fatalf("stats = %+v, want Truncated=true and Partial=true", result.Stats)
	}
	// Resource scope tags are prioritized ahead of span tags when ResourceLimit caps total keys.
	if len(result.Signals) != 2 {
		t.Fatalf("len(Signals) = %d, want 1 resource tag_set + 1 tag_values", len(result.Signals))
	}
	if result.Signals[0].TagScope != "resource" || !slices.Equal(result.Signals[0].TagKeys, []string{"deployment.environment", "service.name"}) {
		t.Fatalf("Signals[0] = %#v, want prioritized resource tags", result.Signals[0])
	}
	truncatedWarnings := 0
	for _, w := range result.Warnings {
		if w.Reason == WarningTruncated {
			truncatedWarnings++
		}
	}
	if truncatedWarnings != 2 {
		t.Fatalf("truncated warnings = %d (%#v), want 2 (tags + tag values)", truncatedWarnings, result.Warnings)
	}
}

func TestBug4HTTP429ReturnsPartialResultsInsteadOfAborting(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{"name": "resource", "tags": []string{"service.name", "deployment.environment"}},
				},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "checkout"}},
			})
		case "/api/v2/search/tag/resource.deployment.environment/values":
			http.Error(w, "too many requests secret-body", http.StatusTooManyRequests)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:            "tempo-prod",
		InstanceID:         "tempo-main",
		BaseURL:            server.URL,
		TagValueNames:      []string{"resource.service.name", "resource.deployment.environment"},
		MaxTagValuesPerTag: 20,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want partial result without aborting claim", err)
	}
	if !result.Stats.Partial {
		t.Fatal("Stats.Partial = false, want true on HTTP 429")
	}
	if result.Stats.RateLimits == 0 {
		t.Fatal("Stats.RateLimits = 0, want > 0 on HTTP 429")
	}
	if !hasWarningReason(result.Warnings, WarningRateLimited) {
		t.Fatalf("warnings = %#v, want %q", result.Warnings, WarningRateLimited)
	}
	if len(result.Signals) < 2 {
		t.Fatalf("len(Signals) = %d, want tag_set and checkout service.name preserved", len(result.Signals))
	}
}

func TestBug5UnknownProviderErrorIsRetryable(t *testing.T) {
	t.Parallel()

	source := testSource(t, &stubEvidenceClient{err: errors.New("transient dns lookup error")})
	_, err := source.Collect(context.Background(), testClaim())
	if err == nil {
		t.Fatal("Collect() error = nil, want classified provider failure")
	}
	var failure ProviderFailure
	if !errors.As(err, &failure) {
		t.Fatalf("Collect() error type = %T, want ProviderFailure", err)
	}
	if failure.FailureClass() != FailureRetryable {
		t.Fatalf("FailureClass() = %q, want %q", failure.FailureClass(), FailureRetryable)
	}
	if failure.TerminalFailure() {
		t.Fatal("TerminalFailure() = true, want false for unknown provider error")
	}
}

func TestBug6FingerprintHasSHA256Prefix(t *testing.T) {
	t.Parallel()

	got := fingerprint("tenant-prod")
	if !strings.HasPrefix(got, "sha256:") {
		t.Fatalf("fingerprint() = %q, want sha256: prefix", got)
	}
	if len(got) != len("sha256:")+64 {
		t.Fatalf("fingerprint() length = %d, want %d", len(got), len("sha256:")+64)
	}
}

func TestBug7URISanitizationInjectedClockAndResourceLimitAbove500(t *testing.T) {
	t.Parallel()

	ctx := EnvelopeContext{
		ScopeID:             "tempo-prod",
		GenerationID:        "gen-1",
		CollectorInstanceID: "collector-1",
		ObservedAt:          time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		SourceURI:           "https://admin:supersecret@tempo.example.test:3200/tempo?token=tok123&api_key=k999&safe=ok#frag-secret",
		SourceInstanceID:    "tempo-main",
	}
	fact, err := NewSourceInstanceEnvelope(ctx, SourceInstance{Provider: ProviderTempo, SourceInstanceID: "tempo-main"}, CollectionStats{Truncated: true})
	if err != nil {
		t.Fatalf("NewSourceInstanceEnvelope() error = %v", err)
	}
	for _, forbidden := range []string{"admin", "supersecret", "tok123", "k999", "frag-secret"} {
		if strings.Contains(fact.SourceRef.URI, forbidden) {
			t.Fatalf("SourceRef.URI leaked %q: %q", forbidden, fact.SourceRef.URI)
		}
	}
	if fact.SourceRef.URI != "https://tempo.example.test:3200/tempo?safe=ok" {
		t.Fatalf("SourceRef.URI = %q, want sanitized URI", fact.SourceRef.URI)
	}
	if fact.Payload["truncated"] != true {
		t.Fatalf("truncated = %v, want true", fact.Payload["truncated"])
	}
	if got := sanitizeURI("://bad url"); got != "" {
		t.Fatalf("sanitizeURI(malformed) = %q, want empty", got)
	}

	got, err := validateTarget(TargetConfig{
		ScopeID:       "tempo:prod",
		InstanceID:    "tempo-main",
		BaseURL:       "https://tempo.example.test",
		ResourceLimit: 1000,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("validateTarget(resource_limit=1000) error = %v, want accepted", err)
	}
	if got.ResourceLimit != 1000 {
		t.Fatalf("ResourceLimit = %d, want 1000", got.ResourceLimit)
	}

	// Verify injected clock flows into HTTPClient and RecordFetch latency.
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	ticks := []time.Time{t0, t0.Add(10 * time.Millisecond), t0.Add(25 * time.Millisecond), t0.Add(50 * time.Millisecond)}
	idx := 0
	clock := func() time.Time {
		if idx >= len(ticks) {
			return ticks[len(ticks)-1]
		}
		v := ticks[idx]
		idx++
		return v
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": "svc"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var recordedLatency time.Duration
	recorder := &latencyRecordingMetrics{onFetch: func(d time.Duration) { recordedLatency = d }}
	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
		Targets: []TargetConfig{{
			ScopeID:    "tempo:parity:prod",
			InstanceID: "tempo-parity",
			BaseURL:    server.URL,
			Enabled:    true,
		}},
		Now:     clock,
		Metrics: recorder,
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}
	res, err := source.Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if !res.Generation.ObservedAt.Equal(t0.Add(10 * time.Millisecond)) {
		t.Fatalf("ObservedAt = %v, want injected clock tick %v", res.Generation.ObservedAt, t0.Add(10*time.Millisecond))
	}
	if recordedLatency <= 0 {
		t.Fatalf("recordedLatency = %v, want positive elapsed from injected clock", recordedLatency)
	}
}

type latencyRecordingMetrics struct {
	recordingMetrics
	onFetch func(time.Duration)
}

func (m *latencyRecordingMetrics) RecordFetch(_ context.Context, _ string, status string, d time.Duration) {
	m.fetchStatus = status
	if m.onFetch != nil {
		m.onFetch(d)
	}
}
