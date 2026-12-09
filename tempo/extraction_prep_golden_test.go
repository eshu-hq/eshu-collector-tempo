// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/factschema"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

// Golden vectors pinned for the standalone Tempo collector after issue #43
// (factschema v0.1.0-rc.21 plaintext trace catalog, sha256:-prefixed
// fingerprints, live freshness_probe emission, scoped tag_set preservation,
// and sanitized source_instance URL).
const (
	goldenTenantFingerprint = "sha256:3a04c5d29101b4160a401683829f6e1dee38501d745caedd9ca715f6def13c70"

	goldenKeySourceInstance = "observability.source_instance:tempo:8867:prod:1:bb5bc634e694a23957399a05a508ae1386bec194cefb12d3a64eed308e784d41"
	goldenKeyFreshnessProbe = "observability.observed_trace_signal:tempo:8867:prod:1:99decbd411cbec2b05d793b1412253c368576b6ff5b86a5a6319f296baba64b4"
	goldenKeyTagSetResource = "observability.observed_trace_signal:tempo:8867:prod:1:87f92f00cc6abac9d774ee373b03c42430f014dfd04d98f288f647d30b5f8b4a"
	goldenKeyTagSetSpan     = "observability.observed_trace_signal:tempo:8867:prod:1:271f71377707cfe797c35d4c8a5e38f9edbd651ecf702895e02a1248bf85ead0"
	goldenKeyTagValues      = "observability.observed_trace_signal:tempo:8867:prod:1:df9b02503cdf0b08b8f1cd12c6bb28905306a9d0707dabb6eca2c110a9e4bdd8"
)

const goldenTagValuesPayload = `{"collector_instance_id":"collector-tempo-parity","declared_match_state":"not_compared","discovered_tag_values":[{"name":"service.name","values":["billing","checkout"]}],"freshness_state":"current","generation_id":"tempo:8867:prod:1","observed_at":"2026-10-01T12:00:00Z","outcome":"observed","provenance":{"provider":"tempo","scope_id":"tempo:parity:prod","source_instance_id":"tempo-parity"},"provider":"tempo","provider_object_uid":"sha256:130b0a3e9ff39af9a9581bfb6d0a9bb7f61ab6b4584d090ca706202fb7c2f343","redaction_applied":true,"redaction_policy_version":"observability-live-tempo-v1","redaction_version":"observability-live-tempo-v1","resource_class":"trace_signal","scope_id":"tempo:parity:prod","signal_kind":"tag_values","source_class":"observed","source_instance_id":"tempo-parity","source_kind":"tempo","tag_name":"resource.service.name","tag_scope":"resource","tag_value_count":2,"tag_value_hashes":["sha256:0c95c7ece1ce1a9750275ef1c6d7ad6b278f70d66592207783ffe7d58474cc01","sha256:c7761e58969f7edd498186641b2021e8477e1bcd230de4cf3435242da4a40d14"]}`

const goldenSourcePayload = `{"collector_instance_id":"collector-tempo-parity","freshness_state":"current","generation_id":"tempo:8867:prod:1","high_cardinality_rejected":0,"observed_at":"2026-10-01T12:00:00Z","outcome":"observed","pages_fetched":3,"partial":false,"provenance":{"provider":"tempo","scope_id":"tempo:parity:prod","source_instance_id":"tempo-parity"},"provider":"tempo","redaction_applied":true,"redaction_policy_version":"observability-live-tempo-v1","redaction_version":"observability-live-tempo-v1","resource_count":4,"sanitized_url":"https://tempo.example.test","scope_id":"tempo:parity:prod","source_class":"observed","source_instance_id":"tempo-parity","source_kind":"tempo","warning_count":0}`

// parityObservedAt is the fixed generation timestamp recorded in the
// parity pack. Stub results carry it explicitly, so every
// identity-bearing field is deterministic across runs.
var parityObservedAt = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

// parityCollectionResult mirrors the recorded parity run: freshness probe,
// scoped resource and span tag sets, plus allowlisted plaintext tag values for
// resource.service.name.
func parityCollectionResult() CollectionResult {
	return CollectionResult{
		Source: SourceInstance{
			Provider:         ProviderTempo,
			SourceInstanceID: "tempo-parity",
		},
		Signals: []TraceSignal{{
			ProviderObjectID:   fingerprintJoined("freshness_probe", "tempo-parity"),
			SignalKind:         SignalKindFreshnessProbe,
			DeclaredMatchState: MatchStateNotCompared,
			FreshnessState:     FreshnessCurrent,
			Outcome:            OutcomeObserved,
		}, {
			ProviderObjectID:   fingerprintJoined("tags", "resource", "service.name"),
			SignalKind:         SignalKindTagSet,
			TagScope:           "resource",
			TagKeys:            []string{"service.name"},
			DeclaredMatchState: MatchStateNotCompared,
			FreshnessState:     FreshnessCurrent,
			Outcome:            OutcomeObserved,
		}, {
			ProviderObjectID:   fingerprintJoined("tags", "span", "http.route"),
			SignalKind:         SignalKindTagSet,
			TagScope:           "span",
			TagKeys:            []string{"http.route"},
			DeclaredMatchState: MatchStateNotCompared,
			FreshnessState:     FreshnessCurrent,
			Outcome:            OutcomeObserved,
		}, {
			ProviderObjectID: fingerprintJoined("tag_values", "resource.service.name"),
			SignalKind:       SignalKindTagValues,
			TagScope:         "resource",
			TagName:          "resource.service.name",
			TagValueCount:    2,
			TagValueHashes:   cleanStringSlice([]string{fingerprint("checkout"), fingerprint("billing")}),
			DiscoveredTagValues: []observabilityv1.LabelValueSet{{
				Name:   "service.name",
				Values: []string{"billing", "checkout"},
			}},
			DeclaredMatchState: MatchStateNotCompared,
			FreshnessState:     FreshnessCurrent,
			Outcome:            OutcomeObserved,
		}},
		ObservedAt: parityObservedAt,
		Stats: CollectionStats{
			PagesFetched: 3,
		},
	}
}

func collectParityResult(t *testing.T, source *ClaimedSource) testResult {
	t.Helper()

	got, err := source.Collect(context.Background(), parityTestClaim(t, defaultClaimSpec()))
	if err != nil {
		t.Fatalf("Collect(parity) error = %v, want nil", err)
	}
	if len(got.Facts) == 0 {
		t.Fatal("Collect(parity) emitted no facts")
	}
	return testResult{result: got}
}

func TestExtractionPrepGoldenVectors(t *testing.T) {
	t.Parallel()

	if got := fingerprint("tenant-prod"); got != goldenTenantFingerprint {
		t.Errorf("fingerprint(tenant) = %q, want golden %q", got, goldenTenantFingerprint)
	}
	res := collectParityResult(t, testSource(t, &stubEvidenceClient{result: parityCollectionResult()}))
	wantKeys := []string{
		goldenKeySourceInstance,
		goldenKeyFreshnessProbe,
		goldenKeyTagSetResource,
		goldenKeyTagSetSpan,
		goldenKeyTagValues,
	}
	if len(res.facts()) != len(wantKeys) {
		t.Fatalf("parity facts = %d, want %d", len(res.facts()), len(wantKeys))
	}
	for i, want := range wantKeys {
		if res.facts()[i].StableKey != want {
			t.Errorf("parity fact[%d] StableKey = %q, want golden %q", i, res.facts()[i].StableKey, want)
		}
	}
	counts := res.countByKind()
	for kind, want := range map[string]int{KindSourceInstance: 1, KindObservedTraceSignal: 4} {
		if got := counts[kind]; got != want {
			t.Errorf("parity kind %s count = %d, want %d", kind, got, want)
		}
		delete(counts, kind)
	}
	for kind, got := range counts {
		t.Errorf("parity emitted unexpected kind %s x%d", kind, got)
	}
	if err := res.validate(); err != nil {
		t.Errorf("parity ValidateResult() error = %v, want validator-clean output", err)
	}
}

func TestExtractionPrepGoldenTagValuesPayload(t *testing.T) {
	t.Parallel()

	res := collectParityResult(t, testSource(t, &stubEvidenceClient{result: parityCollectionResult()}))
	var found bool
	for _, fact := range res.facts() {
		uid, _ := fact.Payload["provider_object_uid"].(string)
		if fact.Kind != KindObservedTraceSignal || uid != fingerprintJoined("tag_values", "resource.service.name") {
			continue
		}
		found = true
		raw, err := json.Marshal(fact.Payload)
		if err != nil {
			t.Fatalf("json.Marshal(tag_values payload) error = %v", err)
		}
		if string(raw) != goldenTagValuesPayload {
			t.Errorf("tag_values payload bytes differ from golden:\n got: %s\nwant: %s", string(raw), goldenTagValuesPayload)
		}
		decoded, err := factschema.DecodeObservabilityObservedTraceSignal(factschema.Envelope{
			FactKind:      fact.Kind,
			SchemaVersion: fact.SchemaVersion,
			Payload:       fact.Payload,
		})
		if err != nil {
			t.Fatalf("DecodeObservabilityObservedTraceSignal() error = %v", err)
		}
		if decoded.TagScope == nil || *decoded.TagScope != "resource" {
			t.Errorf("decoded.TagScope = %v, want resource", decoded.TagScope)
		}
		if len(decoded.DiscoveredTagValues) != 1 || decoded.DiscoveredTagValues[0].Name != "service.name" {
			t.Errorf("decoded.DiscoveredTagValues = %#v, want service.name values", decoded.DiscoveredTagValues)
		}
	}
	if !found {
		t.Fatal("no observed_trace_signal fact for the recorded tag-values identity")
	}
}

func TestExtractionPrepGoldenSourcePayload(t *testing.T) {
	t.Parallel()

	res := collectParityResult(t, testSource(t, &stubEvidenceClient{result: parityCollectionResult()}))
	var found bool
	for _, fact := range res.facts() {
		if fact.Kind != KindSourceInstance {
			continue
		}
		found = true
		raw, err := json.Marshal(fact.Payload)
		if err != nil {
			t.Fatalf("json.Marshal(source_instance payload) error = %v", err)
		}
		if string(raw) != goldenSourcePayload {
			t.Errorf("source_instance payload bytes differ from golden:\n got: %s\nwant: %s", string(raw), goldenSourcePayload)
		}
		decoded, err := factschema.DecodeObservabilitySourceInstance(factschema.Envelope{
			FactKind:      fact.Kind,
			SchemaVersion: fact.SchemaVersion,
			Payload:       fact.Payload,
		})
		if err != nil {
			t.Fatalf("DecodeObservabilitySourceInstance() error = %v", err)
		}
		if decoded.SanitizedURL == nil || *decoded.SanitizedURL != "https://tempo.example.test" {
			t.Errorf("decoded.SanitizedURL = %v, want https://tempo.example.test", decoded.SanitizedURL)
		}
	}
	if !found {
		t.Fatal("no observability.source_instance fact")
	}
}

// parityRecordedEnvelope is one recorded envelope from the carried parity
// pack (testdata/8867-parity-tempo.json).
type parityRecordedEnvelope struct {
	FactKind      string `json:"FactKind"`
	StableFactKey string `json:"StableFactKey"`
}

func loadRecordedParityKeys(t *testing.T) []parityRecordedEnvelope {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("testdata", "8867-parity-tempo.json"))
	if err != nil {
		t.Fatalf("ReadFile(8867-parity-tempo.json) error = %v, want nil", err)
	}
	var envs []parityRecordedEnvelope
	if err := json.Unmarshal(raw, &envs); err != nil {
		t.Fatalf("Unmarshal parity pack error = %v, want nil", err)
	}
	return envs
}

func TestParityPackCarriedIntact(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("testdata", "8867-parity-tempo.json"))
	if err != nil {
		t.Fatalf("ReadFile(8867-parity-tempo.json) error = %v, want nil", err)
	}
	var envs []struct {
		FactKind      string `json:"FactKind"`
		GenerationID  string `json:"GenerationID"`
		SchemaVersion string `json:"SchemaVersion"`
		CollectorKind string `json:"CollectorKind"`
		FencingToken  int64  `json:"FencingToken"`
		StableFactKey string `json:"StableFactKey"`
	}
	if err := json.Unmarshal(raw, &envs); err != nil {
		t.Fatalf("Unmarshal parity pack error = %v, want nil", err)
	}
	if len(envs) != 5 {
		t.Fatalf("len(parity pack) = %d, want 5 (source_instance + freshness_probe + 2 scoped tag_sets + tag_values)", len(envs))
	}
	wantKinds := []string{
		"observability.source_instance",
		"observability.observed_trace_signal",
		"observability.observed_trace_signal",
		"observability.observed_trace_signal",
		"observability.observed_trace_signal",
	}
	for i, want := range wantKinds {
		if envs[i].FactKind != want {
			t.Errorf("pack[%d].FactKind = %q, want %q", i, envs[i].FactKind, want)
		}
		if envs[i].SchemaVersion != SchemaVersionV1 {
			t.Errorf("pack[%d].SchemaVersion = %q, want 1.0.0", i, envs[i].SchemaVersion)
		}
		if envs[i].GenerationID != "tempo:8867:prod:1" || envs[i].FencingToken != 7 {
			t.Errorf("pack[%d] lost generation binding: %+v", i, envs[i])
		}
		if envs[i].CollectorKind != CollectorKind {
			t.Errorf("pack[%d].CollectorKind = %q, want %q", i, envs[i].CollectorKind, CollectorKind)
		}
		if envs[i].StableFactKey == "" {
			t.Errorf("pack[%d] carries no stable key", i)
		}
	}
}

// parityLiveServer mirrors the in-tree parity httptest server: echo plus
// the tag search and one tag-values endpoint with a fixed recording.
func parityLiveServer(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/echo", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/api/v2/search/tags", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tagNames":["resource.service.name","span.http.route"],` +
			`"scopes":[{"name":"resource","tags":["resource.service.name"]}]}`))
	})
	mux.HandleFunc("/api/v2/search/tag/resource.service.name/values", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tagValues":[` +
			`{"type":"string","value":"checkout"},` +
			`{"type":"string","value":"billing"}]}`))
	})
	return httptest.NewServer(mux)
}

// TestExtractionPrepLiveKeysMatchParityPack drives the real HTTP client
// against the recorded-shape server and proves the live emission half
// reproduces the recorded stable keys: the same keys the stub path pins
// above and the ones carried in the parity pack.
func TestExtractionPrepLiveKeysMatchParityPack(t *testing.T) {
	t.Parallel()

	server := parityLiveServer(t)
	t.Cleanup(server.Close)

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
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
		Now: func() time.Time { return parityObservedAt },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource(live) error = %v, want nil", err)
	}
	got, err := source.Collect(context.Background(), parityTestClaim(t, defaultClaimSpec()))
	if err != nil {
		t.Fatalf("Collect(live) error = %v, want nil", err)
	}
	wantKeys := []string{
		goldenKeySourceInstance,
		goldenKeyFreshnessProbe,
		goldenKeyTagSetResource,
		goldenKeyTagSetSpan,
		goldenKeyTagValues,
	}
	if len(got.Facts) != len(wantKeys) {
		t.Fatalf("live facts = %d, want %d", len(got.Facts), len(wantKeys))
	}
	for i, want := range wantKeys {
		if got.Facts[i].StableKey != want {
			t.Errorf("live fact[%d] StableKey = %q, want golden %q", i, got.Facts[i].StableKey, want)
		}
	}
	recorded := loadRecordedParityKeys(t)
	if len(recorded) != len(wantKeys) {
		t.Fatalf("recorded pack facts = %d, want %d", len(recorded), len(wantKeys))
	}
	for i, want := range wantKeys {
		if recorded[i].StableFactKey != want {
			t.Errorf("recorded pack fact[%d] StableFactKey = %q, want golden %q", i, recorded[i].StableFactKey, want)
		}
		if got.Facts[i].StableKey != recorded[i].StableFactKey {
			t.Errorf("live fact[%d] diverged from recorded pack: %q vs %q", i, got.Facts[i].StableKey, recorded[i].StableFactKey)
		}
	}
}
