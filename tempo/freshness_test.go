// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func assertSHA256FreshnessHint(t *testing.T, hint string) {
	t.Helper()

	if hint == "tempo_observed_metadata" {
		t.Fatalf("FreshnessHint = %q, must not be the legacy constant", hint)
	}
	digest, ok := strings.CutPrefix(hint, "sha256:")
	if !ok {
		t.Fatalf("FreshnessHint = %q, want sha256:<64 lowercase hex>", hint)
	}
	if len(digest) != 64 {
		t.Fatalf("FreshnessHint digest length = %d (%q), want 64 hex chars", len(digest), hint)
	}
	if digest != strings.ToLower(digest) {
		t.Fatalf("FreshnessHint = %q, want lowercase hex", hint)
	}
	if _, err := hex.DecodeString(digest); err != nil {
		t.Fatalf("FreshnessHint = %q has invalid hex: %v", hint, err)
	}
}

func TestCollectFreshnessHintIsContentDigest(t *testing.T) {
	t.Parallel()

	source := testSource(t, &stubEvidenceClient{result: stubSnapshot()})
	got, err := source.Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("Collect() error = %v, want nil", err)
	}
	assertSHA256FreshnessHint(t, got.Generation.FreshnessHint)
}

func TestCollectFreshnessHintStableAcrossRunsAndTimestamps(t *testing.T) {
	t.Parallel()

	firstSnapshot := stubSnapshot()
	firstSnapshot.ObservedAt = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

	secondSnapshot := stubSnapshot()
	secondSnapshot.ObservedAt = time.Date(2026, 10, 1, 13, 45, 19, 987654321, time.UTC)
	secondSnapshot.Stats.Retries = 2
	secondSnapshot.Stats.RateLimits = 1

	firstClaim := testClaim()
	firstClaim.GenerationID = "tempo:8867:prod:1"
	firstClaim.SourceRunID = "run-1"
	firstClaim.WorkItemID = "work-1"
	firstClaim.FencingToken = "7"
	firstClaim.Attempt = 1

	secondClaim := testClaim()
	secondClaim.GenerationID = "tempo:8867:prod:2"
	secondClaim.SourceRunID = "run-2"
	secondClaim.WorkItemID = "work-2"
	secondClaim.FencingToken = "8"
	secondClaim.Attempt = 2
	secondClaim.Deadline = secondClaim.Deadline.Add(2 * time.Hour)

	first, err := testSource(t, &stubEvidenceClient{result: firstSnapshot}).Collect(context.Background(), firstClaim)
	if err != nil {
		t.Fatalf("first Collect() error = %v, want nil", err)
	}
	second, err := testSource(t, &stubEvidenceClient{result: secondSnapshot}).Collect(context.Background(), secondClaim)
	if err != nil {
		t.Fatalf("second Collect() error = %v, want nil", err)
	}

	assertSHA256FreshnessHint(t, first.Generation.FreshnessHint)
	if first.Generation.FreshnessHint != second.Generation.FreshnessHint {
		t.Fatalf(
			"FreshnessHint drifted across identical observations with different timestamps/generations:\nfirst:  %q\nsecond: %q",
			first.Generation.FreshnessHint,
			second.Generation.FreshnessHint,
		)
	}
}

func TestCollectFreshnessHintOrderIndependent(t *testing.T) {
	t.Parallel()

	ordered := stubSnapshot()
	ordered.Warnings = []Warning{
		{ResourceClass: ResourceClassTraceSignal, ResourceID: "tag:a", Reason: WarningRateLimited},
		{ResourceClass: ResourceClassTraceSignal, ResourceID: "tag:b", Reason: WarningHighCardinality},
	}

	reordered := stubSnapshot()
	reordered.Signals = []TraceSignal{
		{
			ProviderObjectID: "tagvalues:resource.service.name",
			SignalKind:       SignalKindTagValues,
			TagScope:         "resource",
			TagName:          "resource.service.name",
			TagValueCount:    2,
			TagValueHashes:   []string{"recorded-b", "recorded-a"},
		},
		{
			ProviderObjectID: "tagset:service.name",
			SignalKind:       SignalKindTagSet,
			TagKeys:          []string{"http.route", "service.name"},
		},
	}
	reordered.Warnings = []Warning{
		{ResourceClass: ResourceClassTraceSignal, ResourceID: "tag:b", Reason: WarningHighCardinality},
		{ResourceClass: ResourceClassTraceSignal, ResourceID: "tag:a", Reason: WarningRateLimited},
	}
	reordered.ObservedAt = ordered.ObservedAt.Add(15 * time.Minute)

	first, err := testSource(t, &stubEvidenceClient{result: ordered}).Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("ordered Collect() error = %v, want nil", err)
	}
	secondClaim := testClaim()
	secondClaim.GenerationID = "tempo:8867:prod:reordered"
	second, err := testSource(t, &stubEvidenceClient{result: reordered}).Collect(context.Background(), secondClaim)
	if err != nil {
		t.Fatalf("reordered Collect() error = %v, want nil", err)
	}

	assertSHA256FreshnessHint(t, first.Generation.FreshnessHint)
	if first.Generation.FreshnessHint != second.Generation.FreshnessHint {
		t.Fatalf(
			"FreshnessHint depended on signal/warning/tag ordering:\nordered:   %q\nreordered: %q",
			first.Generation.FreshnessHint,
			second.Generation.FreshnessHint,
		)
	}
}

func TestCollectFreshnessHintChangesWhenObservedMetadataChanges(t *testing.T) {
	t.Parallel()

	baseline, err := testSource(t, &stubEvidenceClient{result: stubSnapshot()}).Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("baseline Collect() error = %v, want nil", err)
	}
	assertSHA256FreshnessHint(t, baseline.Generation.FreshnessHint)

	mutations := []struct {
		name   string
		mutate func(*CollectionResult)
	}{
		{
			name: "added tag key",
			mutate: func(r *CollectionResult) {
				r.Signals[0].TagKeys = append(append([]string(nil), r.Signals[0].TagKeys...), "deployment.environment")
			},
		},
		{
			name: "changed tag value hash",
			mutate: func(r *CollectionResult) {
				r.Signals[1].TagValueHashes = []string{"recorded-a", "recorded-c"}
			},
		},
		{
			name: "added signal",
			mutate: func(r *CollectionResult) {
				r.Signals = append(r.Signals, TraceSignal{
					ProviderObjectID: "tagvalues:span.http.route",
					SignalKind:       SignalKindTagValues,
					TagScope:         "span",
					TagName:          "span.http.route",
					TagValueCount:    1,
					TagValueHashes:   []string{"route-a"},
				})
			},
		},
		{
			name: "removed signal",
			mutate: func(r *CollectionResult) {
				r.Signals = r.Signals[:1]
			},
		},
		{
			name: "changed signal freshness state",
			mutate: func(r *CollectionResult) {
				r.Signals[0].FreshnessState = FreshnessStale
			},
		},
		{
			name: "changed signal manually created",
			mutate: func(r *CollectionResult) {
				r.Signals[0].ManuallyCreated = true
			},
		},
		{
			name: "added warning",
			mutate: func(r *CollectionResult) {
				r.Warnings = append(r.Warnings, Warning{
					ResourceClass: ResourceClassTraceSignal,
					ResourceID:    "tag:http.route",
					Reason:        WarningHighCardinality,
				})
			},
		},
		{
			name: "changed warning reason",
			mutate: func(r *CollectionResult) {
				r.Warnings[0].Reason = WarningPermissionHidden
			},
		},
		{
			name: "changed partial flag",
			mutate: func(r *CollectionResult) {
				r.Stats.Partial = true
			},
		},
		{
			name: "changed pages fetched",
			mutate: func(r *CollectionResult) {
				r.Stats.PagesFetched++
			},
		},
		{
			name: "changed tenant fingerprint",
			mutate: func(r *CollectionResult) {
				r.Source.TenantPresent = true
				r.Source.TenantRedacted = true
				r.Source.TenantFingerprint = fingerprint("tenant-prod")
			},
		},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mutated := stubSnapshot()
			tc.mutate(&mutated)
			got, err := testSource(t, &stubEvidenceClient{result: mutated}).Collect(context.Background(), testClaim())
			if err != nil {
				t.Fatalf("Collect(%s) error = %v, want nil", tc.name, err)
			}
			assertSHA256FreshnessHint(t, got.Generation.FreshnessHint)
			if got.Generation.FreshnessHint == baseline.Generation.FreshnessHint {
				t.Fatalf("FreshnessHint did not change for %s: still %q", tc.name, got.Generation.FreshnessHint)
			}
		})
	}
}

func TestContentDigestFreshnessHintDirectEdgeCases(t *testing.T) {
	t.Parallel()

	emptyNil := contentDigestFreshnessHint(nil)
	emptySlice := contentDigestFreshnessHint([]collector.Fact{})
	assertSHA256FreshnessHint(t, emptyNil)
	if emptyNil != emptySlice {
		t.Fatalf("nil vs empty facts digest mismatch: %q vs %q", emptyNil, emptySlice)
	}

	got, err := testSource(t, &stubEvidenceClient{result: stubSnapshot()}).Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("Collect() error = %v, want nil", err)
	}
	originalKeys := make([]string, len(got.Facts))
	for i, fact := range got.Facts {
		originalKeys[i] = fact.StableKey
	}
	reversed := slices.Clone(got.Facts)
	slices.Reverse(reversed)

	forwardDigest := contentDigestFreshnessHint(got.Facts)
	reversedDigest := contentDigestFreshnessHint(reversed)
	if forwardDigest != reversedDigest {
		t.Fatalf("fact permutation changed digest:\nforward:  %q\nreversed: %q", forwardDigest, reversedDigest)
	}
	for i, fact := range got.Facts {
		if fact.StableKey != originalKeys[i] {
			t.Fatalf("input facts slice was mutated at index %d", i)
		}
		if _, ok := fact.Payload["observed_at"]; !ok {
			t.Fatalf("fact[%d] Payload lost observed_at during digest", i)
		}
		if _, ok := fact.Payload["generation_id"]; !ok {
			t.Fatalf("fact[%d] Payload lost generation_id during digest", i)
		}
	}

	nilPayload := contentDigestFreshnessHint([]collector.Fact{{
		Kind:      KindSourceInstance,
		StableKey: "plain-stable-key",
		Payload:   nil,
	}})
	emptyPayload := contentDigestFreshnessHint([]collector.Fact{{
		Kind:      KindSourceInstance,
		StableKey: "plain-stable-key",
		Payload:   map[string]any{},
	}})
	if nilPayload != emptyPayload {
		t.Fatalf("nil vs empty payload map mismatch: %q vs %q", nilPayload, emptyPayload)
	}

	redactedA := contentDigestFreshnessHint([]collector.Fact{{
		Kind:      KindSourceInstance,
		StableKey: "k",
		Redactions: []collector.Redaction{
			{Field: "b", Reason: "r1"},
			{Field: "a", Reason: "r2"},
			{Field: "a", Reason: "r1"},
		},
	}})
	redactedB := contentDigestFreshnessHint([]collector.Fact{{
		Kind:      KindSourceInstance,
		StableKey: "k",
		Redactions: []collector.Redaction{
			{Field: "a", Reason: "r1"},
			{Field: "a", Reason: "r2"},
			{Field: "b", Reason: "r1"},
		},
	}})
	if redactedA != redactedB {
		t.Fatalf("redaction ordering changed digest: %q vs %q", redactedA, redactedB)
	}

	unmarshalable := contentDigestFreshnessHint([]collector.Fact{{
		Kind:      KindSourceInstance,
		StableKey: "k",
		Payload:   map[string]any{"bad": func() {}},
	}})
	assertSHA256FreshnessHint(t, unmarshalable)
}

func TestCollectLiveHTTPFreshnessHintStableAcrossRuns(t *testing.T) {
	t.Parallel()

	server := parityLiveServer(t)
	t.Cleanup(server.Close)

	clockStep := 0
	baseTime := time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC)
	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
		Now: func() time.Time {
			clockStep++
			return baseTime.Add(time.Duration(clockStep) * time.Minute)
		},
		Targets: []TargetConfig{{
			ScopeID:              "tempo:parity:prod",
			InstanceID:           "tempo-parity",
			BaseURL:              server.URL,
			ResourceLimit:        100,
			TagValueNames:        []string{"resource.service.name"},
			MaxTagValuesPerTag:   20,
			Enabled:              true,
			FreshnessProbeEnable: true,
			Lookback:             time.Hour,
		}},
	})
	if err != nil {
		t.Fatalf("NewClaimedSource(live) error = %v, want nil", err)
	}

	firstClaim := parityTestClaim(t, testClaimSpec{GenerationID: "tempo:live:1"})
	first, err := source.Collect(context.Background(), firstClaim)
	if err != nil {
		t.Fatalf("first Collect(live) error = %v, want nil", err)
	}
	secondClaim := parityTestClaim(t, testClaimSpec{GenerationID: "tempo:live:2"})
	second, err := source.Collect(context.Background(), secondClaim)
	if err != nil {
		t.Fatalf("second Collect(live) error = %v, want nil", err)
	}

	assertSHA256FreshnessHint(t, first.Generation.FreshnessHint)
	if first.Generation.ObservedAt.Equal(second.Generation.ObservedAt) {
		t.Fatalf("expected distinct live ObservedAt timestamps, both were %v", first.Generation.ObservedAt)
	}
	if first.Generation.FreshnessHint != second.Generation.FreshnessHint {
		t.Fatalf(
			"live HTTP FreshnessHint drifted across identical runs:\nfirst:  %q\nsecond: %q",
			first.Generation.FreshnessHint,
			second.Generation.FreshnessHint,
		)
	}
}
